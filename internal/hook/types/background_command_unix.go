//go:build !windows

package types

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/ioutil"
)

const (
	defaultBackgroundReadyTimeout = 30 * time.Second
	defaultBackgroundStopTimeout  = 10 * time.Second
	backgroundWaitDelay           = 5 * time.Second
	backgroundDrainCap            = 500 * time.Millisecond
	backgroundPollInterval        = 10 * time.Millisecond
	backgroundReadyFDEnv          = "BACKREST_READY_FD=3"
)

type stopState int

const (
	stopNone stopState = iota
	stopStopping
	stopExiting
)

type bgTermResult struct {
	premature  bool
	waitErr    error
	forcedKill bool
	ctxErr     error
}

type backgroundCommandState struct {
	pid          int
	readyR       *os.File
	outputWriter *ioutil.LinePrefixer
	cleanup      func()
	stopTimeout  time.Duration

	exited chan struct{} // closed once after waitErr and reaped are set

	mu           sync.Mutex
	reaped       bool
	groupGone    bool
	waitErr      error
	stopState    stopState
	escalatedErr error

	stopDone     chan struct{}
	termRes      bgTermResult
	escalateOnce sync.Once
	escalateCh   chan struct{}
}

func (s *backgroundCommandState) signalGroup(sig syscall.Signal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupGone {
		return syscall.ESRCH
	}
	err := syscall.Kill(-s.pid, sig)
	if s.reaped && errors.Is(err, syscall.ESRCH) {
		s.groupGone = true
	}
	return err
}

func (s *backgroundCommandState) escalate(ctxErr error) {
	s.mu.Lock()
	if s.escalatedErr == nil && ctxErr != nil {
		s.escalatedErr = ctxErr
	}
	s.mu.Unlock()
	s.escalateOnce.Do(func() {
		close(s.escalateCh)
	})
}

func (s *backgroundCommandState) closeResources() {
	if s.readyR != nil {
		_ = s.readyR.Close()
		s.readyR = nil
	}
	if s.outputWriter != nil {
		_ = s.outputWriter.Close()
		s.outputWriter = nil
	}
	if s.cleanup != nil {
		s.cleanup()
		s.cleanup = nil
	}
}

// drainGroup waits up to cap for the process group to disappear (ESRCH) after
// SIGKILL without re-sending signals or reacting to escalateCh.
func (s *backgroundCommandState) drainGroup(cap time.Duration) {
	if err := s.signalGroup(0); errors.Is(err, syscall.ESRCH) {
		return
	}
	deadline := time.Now().Add(cap)
	ticker := time.NewTicker(backgroundPollInterval)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		<-ticker.C
		if err := s.signalGroup(0); errors.Is(err, syscall.ESRCH) {
			return
		}
	}
}

// waitGroupExit waits until the process group disappears (ESRCH), sending
// SIGKILL once and draining briefly if deadline expires or escalateCh closes.
func (s *backgroundCommandState) waitGroupExit(deadline time.Time) (forcedKill bool, ctxErr error) {
	if err := s.signalGroup(0); errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	ticker := time.NewTicker(backgroundPollInterval)
	defer ticker.Stop()
	for {
		if err := s.signalGroup(0); errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		if time.Now().After(deadline) {
			_ = s.signalGroup(syscall.SIGKILL)
			s.drainGroup(backgroundDrainCap)
			return true, nil
		}
		select {
		case <-s.escalateCh:
			_ = s.signalGroup(syscall.SIGKILL)
			s.drainGroup(backgroundDrainCap)
			s.mu.Lock()
			err := s.escalatedErr
			s.mu.Unlock()
			return true, err
		case <-ticker.C:
		}
	}
}

// terminate runs a single serialized SIGTERM -> timeout -> SIGKILL -> group-drain
// transition across Enter abort, LiveCtx cancellation, and Exit. Concurrent or
// subsequent callers join the in-flight transition without double-sending SIGTERM
// or resetting the grace timer, while still escalating to SIGKILL if their ctx cancels.
func (s *backgroundCommandState) terminate(ctx context.Context, state stopState, timeout time.Duration, immediateKill bool) bgTermResult {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.stopState != stopNone {
		escalateLive := state == stopStopping && s.stopState == stopExiting
		s.mu.Unlock()
		if escalateLive {
			s.escalate(context.Canceled)
		}
		select {
		case <-s.stopDone:
			return s.termRes
		case <-ctx.Done():
			s.escalate(ctx.Err())
			<-s.stopDone
			return s.termRes
		}
	}
	s.stopState = state
	premature := s.reaped
	s.mu.Unlock()

	defer close(s.stopDone)
	stopWatch := context.AfterFunc(ctx, func() { s.escalate(ctx.Err()) })
	defer stopWatch()

	res := bgTermResult{premature: premature}
	deadline := time.Now().Add(timeout)

	killAndWait := func() {
		res.forcedKill = true
		_ = s.signalGroup(syscall.SIGKILL)
		<-s.exited
		res.waitErr = s.readWaitErr()
	}

	if immediateKill {
		killAndWait()
		s.drainGroup(backgroundDrainCap)
		s.termRes = res
		return res
	}

	if err := s.signalGroup(syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		killAndWait()
		s.drainGroup(backgroundDrainCap)
		res.waitErr = fmt.Errorf("send SIGTERM to process group %d: %w (wait err: %v)", s.pid, err, res.waitErr)
		s.termRes = res
		return res
	}

	leaderTermRetried := premature
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	ticker := time.NewTicker(backgroundPollInterval)
	defer ticker.Stop()

waitLoop:
	for {
		select {
		case <-s.exited:
			res.waitErr = s.readWaitErr()
			break waitLoop
		case <-timer.C:
			killAndWait()
			break waitLoop
		case <-s.escalateCh:
			s.mu.Lock()
			res.ctxErr = s.escalatedErr
			s.mu.Unlock()
			killAndWait()
			break waitLoop
		case <-ticker.C:
			if !leaderTermRetried && errors.Is(syscall.Kill(s.pid, 0), syscall.ESRCH) {
				leaderTermRetried = true
				_ = s.signalGroup(syscall.SIGTERM)
			}
		}
	}

	if res.forcedKill {
		s.drainGroup(backgroundDrainCap)
	} else {
		if !leaderTermRetried && !errors.Is(s.signalGroup(0), syscall.ESRCH) {
			leaderTermRetried = true
			_ = s.signalGroup(syscall.SIGTERM)
		}
		groupForced, groupCtxErr := s.waitGroupExit(deadline)
		if groupForced {
			res.forcedKill = true
			res.ctxErr = groupCtxErr
		}
	}
	s.termRes = res
	return res
}

func (s *backgroundCommandState) readWaitErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitErr
}

func (h *backgroundCommandHandler) Bind(hook *v1.Hook, _ []*v1.Hook_ScopeTrigger) BoundHook {
	return BoundHook{
		Name:    h.Name(),
		Binding: &backgroundCommandBinding{h: h, hook: hook},
	}
}

type backgroundCommandBinding struct {
	h     *backgroundCommandHandler
	hook  *v1.Hook
	state *backgroundCommandState
	op    Op
}

func (b *backgroundCommandBinding) OnEdge(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	if !ev.IsEnter() {
		return nil
	}
	op, err := ops.StartOp(ctx, ev)
	if err != nil {
		return err
	}
	st, err := b.h.enter(op.Ctx(), ev, b.hook)
	if err != nil {
		return op.Finish(err)
	}
	b.state = st
	b.op = op
	return nil
}

func (b *backgroundCommandBinding) Teardown(ctx context.Context, _ EdgeEvent, _ OpRunner) error {
	if b.op == nil {
		return nil
	}
	op, st := b.op, b.state
	b.op = nil
	b.state = nil
	return op.Finish(b.h.exit(ctx, st))
}

func (backgroundCommandHandler) enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (*backgroundCommandState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bg := hook.GetActionBackgroundCommand()
	if bg == nil || strings.TrimSpace(bg.Command) == "" {
		return nil, errors.New("background command script is required")
	}

	readyTimeout := time.Duration(positiveOrDefault(bg.ReadyTimeoutSeconds, int(defaultBackgroundReadyTimeout/time.Second))) * time.Second
	stopTimeout := time.Duration(positiveOrDefault(bg.StopTimeoutSeconds, int(defaultBackgroundStopTimeout/time.Second))) * time.Second

	execArgs, command, stdin, cleanup, err := prepareCommandExec(bg.Command, ev.Vars, runtime.GOOS)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()

	readyR, readyW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create BACKREST_READY_FD pipe: %w", err)
	}

	outputWriter, stdout := openCommandLogWriters(ctx, execArgs, command)

	// Do not use exec.CommandContext: the background process must survive past Enter.
	execCmd := exec.Command(execArgs[0], execArgs[1:]...)
	execCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	execCmd.WaitDelay = backgroundWaitDelay
	execCmd.ExtraFiles = []*os.File{readyW}
	execCmd.Env = append(os.Environ(), backgroundReadyFDEnv)
	execCmd.Stdin = stdin
	execCmd.Stdout = stdout
	execCmd.Stderr = stdout

	startErr := execCmd.Start()
	_ = readyW.Close()
	if startErr != nil {
		_ = readyR.Close()
		_ = outputWriter.Close()
		return nil, fmt.Errorf("start background command: %w", startErr)
	}

	st := &backgroundCommandState{
		pid:          execCmd.Process.Pid,
		readyR:       readyR,
		outputWriter: outputWriter,
		cleanup:      cleanup,
		stopTimeout:  stopTimeout,
		exited:       make(chan struct{}),
		stopDone:     make(chan struct{}),
		escalateCh:   make(chan struct{}),
	}
	cleanup = nil
	ready := false
	defer func() {
		if !ready {
			st.closeResources()
		}
	}()

	go func() {
		waitErr := execCmd.Wait()
		st.mu.Lock()
		st.waitErr = waitErr
		st.reaped = true
		st.mu.Unlock()
		close(st.exited)
	}()

	readyCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 1)
		n, readErr := readyR.Read(buf)
		if n > 0 {
			readyCh <- nil
			// Drain further bytes so multi-byte writes (e.g. `echo ready >&"$BACKREST_READY_FD"`)
			// never hit SIGPIPE; do not block readiness on EOF from inherited grandchildren.
			_, _ = io.Copy(io.Discard, readyR)
			return
		}
		if readErr == nil || errors.Is(readErr, io.EOF) {
			readyCh <- errors.New("background command closed BACKREST_READY_FD before signaling readiness")
		} else {
			readyCh <- fmt.Errorf("reading BACKREST_READY_FD: %w", readErr)
		}
	}()

	abortGrace := min(stopTimeout, 2*time.Second)
	readyTimer := time.NewTimer(readyTimeout)
	defer readyTimer.Stop()

	select {
	case err := <-readyCh:
		if err != nil {
			st.terminate(context.Background(), stopStopping, abortGrace, false)
			return nil, err
		}
	case <-st.exited:
		// The child closes its copy of readyW before Wait() returns, so any
		// readiness byte written right before exit is already buffered.
		drainTimer := time.NewTimer(min(abortGrace, backgroundDrainCap))
		gotReady := false
		select {
		case readyErr := <-readyCh:
			gotReady = readyErr == nil
		case <-ctx.Done():
		case <-drainTimer.C:
		}
		drainTimer.Stop()
		if gotReady {
			break
		}
		st.terminate(ctx, stopStopping, abortGrace, false)
		if waitErr := st.readWaitErr(); waitErr != nil {
			return nil, fmt.Errorf("background command exited before signaling readiness: %w", waitErr)
		}
		return nil, errors.New("background command exited before signaling readiness")
	case <-readyTimer.C:
		st.terminate(context.Background(), stopStopping, abortGrace, true)
		return nil, fmt.Errorf("background command did not signal readiness on BACKREST_READY_FD within %v", readyTimeout)
	case <-ctx.Done():
		st.terminate(context.Background(), stopStopping, abortGrace, true)
		return nil, fmt.Errorf("background command startup cancelled: %w", ctx.Err())
	}

	ready = true
	go func() {
		select {
		case <-st.exited:
		case <-ctx.Done():
			st.terminate(context.Background(), stopStopping, st.stopTimeout, false)
		}
	}()

	return st, nil
}

func isCleanBackgroundStop(waitErr error) bool {
	if waitErr == nil {
		return true
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		return false
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		return false
	}
	if ws.Signaled() && (ws.Signal() == syscall.SIGTERM || ws.Signal() == syscall.SIGINT) {
		return true
	}
	status := ws.ExitStatus()
	return status == 128+int(syscall.SIGTERM) || status == 128+int(syscall.SIGINT)
}

func (backgroundCommandHandler) exit(ctx context.Context, st *backgroundCommandState) error {
	if st == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	defer st.closeResources()

	res := st.terminate(ctx, stopExiting, st.stopTimeout, false)
	if res.premature && res.waitErr != nil {
		return fmt.Errorf("background command exited unexpectedly before scope exit: %w", res.waitErr)
	}
	if res.forcedKill {
		label := "background command stop"
		if res.premature {
			label = "background command group cleanup"
		}
		if res.ctxErr != nil {
			return fmt.Errorf("%s interrupted (sent SIGKILL): %w", label, res.ctxErr)
		}
		return fmt.Errorf("%s did not exit within %v after SIGTERM (sent SIGKILL)", label, st.stopTimeout)
	}
	if res.premature || isCleanBackgroundStop(res.waitErr) {
		return nil
	}
	return fmt.Errorf("background command exited with error during stop: %w", res.waitErr)
}
