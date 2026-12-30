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
	"sync/atomic"
	"syscall"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/ioutil"
)

const (
	defaultBackgroundReadyTimeout = 30 * time.Second
	defaultBackgroundStopTimeout  = 10 * time.Second
	backgroundWaitDelay           = 5 * time.Second
	backgroundPollInterval        = 10 * time.Millisecond
	backgroundReadyFDEnv          = "BACKREST_READY_FD=3"
)

type backgroundCommandState struct {
	pid           int
	waitDone      chan error
	processExited chan struct{}
	reapedMu      sync.Mutex
	reaped        bool
	readyR        *os.File
	outputWriter  *ioutil.LinePrefixer
	cleanup       func()
	stopTimeout   time.Duration
	exitStarted   chan struct{}
	liveCanceled  *atomic.Bool
}

func (s *backgroundCommandState) signalGroup(sig syscall.Signal) error {
	s.reapedMu.Lock()
	defer s.reapedMu.Unlock()
	if s.reaped {
		return syscall.ESRCH
	}
	return syscall.Kill(-s.pid, sig)
}

func (s *backgroundCommandState) markReaped() {
	s.reapedMu.Lock()
	s.reaped = true
	s.reapedMu.Unlock()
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

func (s *backgroundCommandState) waitGroupExit(ctx context.Context, deadline time.Time) (forcedKill bool, ctxErr error) {
	ticker := time.NewTicker(backgroundPollInterval)
	defer ticker.Stop()
	for {
		if err := syscall.Kill(-s.pid, 0); errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(-s.pid, syscall.SIGKILL)
			return true, nil
		}
		select {
		case <-ctx.Done():
			_ = syscall.Kill(-s.pid, syscall.SIGKILL)
			return true, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *backgroundCommandState) stopAndDrain(ctx context.Context, stopTimeout time.Duration, immediateKill bool) (waitErr error, forcedKill bool, ctxErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(stopTimeout)
	if immediateKill {
		forcedKill = true
		_ = s.signalGroup(syscall.SIGKILL)
		waitErr = <-s.waitDone
		_, _ = s.waitGroupExit(ctx, time.Now().Add(500*time.Millisecond))
		return waitErr, forcedKill, nil
	}

	if err := s.signalGroup(syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = s.signalGroup(syscall.SIGKILL)
		waitErr = <-s.waitDone
		return fmt.Errorf("send SIGTERM to process group %d: %w (wait err: %v)", s.pid, err, waitErr), true, nil
	}

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	select {
	case waitErr = <-s.waitDone:
	case <-timer.C:
		forcedKill = true
		_ = s.signalGroup(syscall.SIGKILL)
		waitErr = <-s.waitDone
	case <-ctx.Done():
		forcedKill = true
		ctxErr = ctx.Err()
		_ = s.signalGroup(syscall.SIGKILL)
		waitErr = <-s.waitDone
	}

	// Ensure any surviving grandchildren in the process group are reaped or killed.
	groupForced, groupCtxErr := s.waitGroupExit(ctx, deadline)
	if groupForced && !forcedKill {
		forcedKill = true
		ctxErr = groupCtxErr
	}
	return waitErr, forcedKill, ctxErr
}

func (backgroundCommandHandler) Descriptor() *v1.HookTypeDescriptor {
	return spec.DescriptorForAction("actionBackgroundCommand")
}

func (backgroundCommandHandler) KeepOpOpenUntilExit() bool { return true }

func effectiveBackgroundTimeout(seconds int32, fallback time.Duration) time.Duration {
	if seconds <= 0 {
		return fallback
	}
	return time.Duration(seconds) * time.Second
}

func (backgroundCommandHandler) Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (*backgroundCommandState, error) {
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

	readyTimeout := effectiveBackgroundTimeout(bg.ReadyTimeoutSeconds, defaultBackgroundReadyTimeout)
	stopTimeout := effectiveBackgroundTimeout(bg.StopTimeoutSeconds, defaultBackgroundStopTimeout)

	execArgs, command, stdin, cleanup, err := prepareCommandExec(bg.Command, ev.Vars, runtime.GOOS)
	if err != nil {
		return nil, err
	}

	readyR, readyW, err := os.Pipe()
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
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
		if cleanup != nil {
			cleanup()
		}
		return nil, fmt.Errorf("start background command: %w", startErr)
	}

	st := &backgroundCommandState{
		pid:           execCmd.Process.Pid,
		waitDone:      make(chan error, 1),
		processExited: make(chan struct{}),
		readyR:        readyR,
		outputWriter:  outputWriter,
		cleanup:       cleanup,
		stopTimeout:   stopTimeout,
		exitStarted:   make(chan struct{}),
		liveCanceled:  &atomic.Bool{},
	}
	go func() {
		waitErr := execCmd.Wait()
		st.markReaped()
		st.waitDone <- waitErr
		close(st.processExited)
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

	abortGrace := stopTimeout
	if abortGrace > 2*time.Second {
		abortGrace = 2 * time.Second
	}

	readyTimer := time.NewTimer(readyTimeout)
	defer readyTimer.Stop()

	select {
	case err := <-readyCh:
		if err != nil {
			_, _, _ = st.stopAndDrain(context.Background(), abortGrace, false)
			st.closeResources()
			return nil, err
		}
	case waitErr := <-st.waitDone:
		// The child closes its copy of readyW before Wait() returns, so any
		// readiness byte written right before exit is already in the pipe buffer,
		// even if the reader goroutine has not delivered it to readyCh yet.
		// Wait briefly for readyCh to report that byte (or EOF); the timer only
		// expires if a grandchild inherited readyW without writing.
		drainGrace := min(abortGrace, 500*time.Millisecond)
		drainTimer := time.NewTimer(drainGrace)
		gotReady := false
		select {
		case readyErr := <-readyCh:
			gotReady = readyErr == nil
		case <-drainTimer.C:
		}
		drainTimer.Stop()
		if gotReady {
			// Re-queue waitErr so Exit observes the early exit.
			st.waitDone <- waitErr
			break
		}
		_, _ = st.waitGroupExit(context.Background(), time.Now().Add(abortGrace))
		st.closeResources()
		if waitErr != nil {
			return nil, fmt.Errorf("background command exited before signaling readiness: %w", waitErr)
		}
		return nil, errors.New("background command exited before signaling readiness")
	case <-readyTimer.C:
		_, _, _ = st.stopAndDrain(context.Background(), abortGrace, true)
		st.closeResources()
		return nil, fmt.Errorf("background command did not signal readiness on BACKREST_READY_FD within %v", readyTimeout)
	case <-ctx.Done():
		_, _, _ = st.stopAndDrain(context.Background(), abortGrace, true)
		st.closeResources()
		return nil, fmt.Errorf("background command startup cancelled: %w", ctx.Err())
	}

	if ev.LiveCtx != nil {
		go func() {
			select {
			case <-st.exitStarted:
			case <-st.processExited:
			case <-ev.LiveCtx.Done():
				st.liveCanceled.Store(true)
				if err := st.signalGroup(syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
					return
				}
				timer := time.NewTimer(st.stopTimeout)
				defer timer.Stop()
				select {
				case <-st.exitStarted:
				case <-st.processExited:
				case <-timer.C:
					_ = st.signalGroup(syscall.SIGKILL)
				}
			}
		}()
	}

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

func (backgroundCommandHandler) Exit(ctx context.Context, _ EdgeEvent, _ *v1.Hook, st *backgroundCommandState) error {
	if st == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if st.exitStarted != nil {
		close(st.exitStarted)
	}
	defer st.closeResources()

	// Non-blocking check: did the direct process already exit before Exit began?
	select {
	case waitErr := <-st.waitDone:
		_, _ = st.waitGroupExit(ctx, time.Now().Add(st.stopTimeout))
		if st.liveCanceled != nil && st.liveCanceled.Load() && isCleanBackgroundStop(waitErr) {
			return nil
		}
		if waitErr != nil {
			return fmt.Errorf("background command exited unexpectedly before scope exit: %w", waitErr)
		}
		return nil
	default:
	}

	waitErr, forcedKill, ctxErr := st.stopAndDrain(ctx, st.stopTimeout, false)
	if forcedKill {
		if ctxErr != nil {
			return fmt.Errorf("background command stop interrupted (sent SIGKILL): %w", ctxErr)
		}
		return fmt.Errorf("background command did not exit within %v after SIGTERM (sent SIGKILL)", st.stopTimeout)
	}
	if isCleanBackgroundStop(waitErr) {
		return nil
	}
	return fmt.Errorf("background command exited with error during stop: %w", waitErr)
}
