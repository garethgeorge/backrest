//go:build !windows

package types

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
)

func bgHook(script string, readySec, stopSec int32) *v1.Hook {
	return &v1.Hook{
		Action: &v1.Hook_ActionBackgroundCommand{
			ActionBackgroundCommand: &v1.Hook_BackgroundCommand{
				Command:             script,
				ReadyTimeoutSeconds: readySec,
				StopTimeoutSeconds:  stopSec,
			},
		},
	}
}

func TestBackgroundCommand_ReadyFDAndGracefulTrapCleanup(t *testing.T) {
	cleanupFile := filepath.Join(t.TempDir(), "cleaned")
	var logs bytes.Buffer
	ctx := logging.ContextWithWriter(context.Background(), &logs)

	script := fmt.Sprintf(`#!/bin/sh
sleep 30 &
child=$!
trap 'kill "$child" 2>/dev/null; wait "$child" 2>/dev/null; echo cleaned > %q; exit 0' TERM
echo "serving"
echo "ready now" >&"$BACKREST_READY_FD"
echo "still writing" >&"$BACKREST_READY_FD"
wait "$child"
`, cleanupFile)

	h := backgroundCommandHandler{}
	st, err := h.Enter(ctx, EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER}, bgHook(script, 5, 5))
	if err != nil {
		t.Fatalf("Enter: %v\nlogs:\n%s", err, logs.String())
	}

	if err := h.Exit(ctx, EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT}, bgHook(script, 5, 5), st); err != nil {
		t.Fatalf("Exit: %v\nlogs:\n%s", err, logs.String())
	}
	got, err := os.ReadFile(cleanupFile)
	if err != nil {
		t.Fatalf("expected trap cleanup file: %v\nlogs:\n%s", err, logs.String())
	}
	if strings.TrimSpace(string(got)) != "cleaned" {
		t.Fatalf("cleanup file = %q, want cleaned", string(got))
	}
	if !strings.Contains(logs.String(), "serving") {
		t.Fatalf("expected stdout captured in logs, got:\n%s", logs.String())
	}
}

func TestBackgroundCommand_GrandchildInheritingFDAndCleanSIGTERM(t *testing.T) {
	childPidFile := filepath.Join(t.TempDir(), "child.pid")
	script := fmt.Sprintf(`#!/bin/sh
sleep 30 &
echo $! > %q
echo >&"$BACKREST_READY_FD"
wait
`, childPidFile)

	h := backgroundCommandHandler{}
	start := time.Now()
	st, err := h.Enter(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER}, bgHook(script, 5, 5))
	if err != nil {
		t.Fatalf("Enter: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Enter took %v; grandchild inheriting BACKREST_READY_FD must not block readiness", time.Since(start))
	}

	rawPid, err := os.ReadFile(childPidFile)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	childPid, err := strconv.Atoi(strings.TrimSpace(string(rawPid)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", string(rawPid), err)
	}

	if err := h.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT}, bgHook(script, 5, 5), st); err != nil {
		t.Fatalf("Exit should treat SIGTERM/143 as clean stop: %v", err)
	}
	// Process group SIGTERM should leave no live grandchild.
	if err := syscall.Kill(childPid, 0); err == nil {
		_ = syscall.Kill(childPid, syscall.SIGKILL)
		t.Fatalf("expected grandchild pid %d to be terminated with process group", childPid)
	}
}

func TestBackgroundCommand_SigkillEscalationOnIgnoreTerm(t *testing.T) {
	script := `#!/bin/sh
trap '' TERM
echo >&"$BACKREST_READY_FD"
sleep 30
`
	h := backgroundCommandHandler{}
	st, err := h.Enter(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER}, bgHook(script, 5, 1))
	if err != nil {
		t.Fatalf("Enter: %v", err)
	}
	start := time.Now()
	err = h.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT}, bgHook(script, 5, 1), st)
	if err == nil || !strings.Contains(err.Error(), "SIGKILL") {
		t.Fatalf("expected SIGKILL timeout error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("SIGKILL escalation took too long: %v", elapsed)
	}
}

func TestBackgroundCommand_EarlyExitAndMidScopeCrashAndReadyTimeout(t *testing.T) {
	h := backgroundCommandHandler{}

	t.Run("exits before signaling ready", func(t *testing.T) {
		script := "#!/bin/sh\nexit 7\n"
		if _, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, bgHook(script, 5, 2)); err == nil {
			t.Fatal("expected Enter error when command exits before readiness")
		}
	})

	t.Run("crashes mid-scope after signaling ready", func(t *testing.T) {
		script := "#!/bin/sh\necho >&\"$BACKREST_READY_FD\"\nexit 3\n"
		st, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, bgHook(script, 5, 2))
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		select {
		case <-st.exited:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for background command to exit")
		}
		exitErr := h.Exit(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, bgHook(script, 5, 2), st)
		if exitErr == nil || !strings.Contains(exitErr.Error(), "exited unexpectedly") {
			t.Fatalf("expected mid-scope unexpected exit error, got %v", exitErr)
		}
	})

	t.Run("readiness timeout kills process group", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "pid")
		script := fmt.Sprintf("#!/bin/sh\necho $$ > %q\nsleep 30\n", pidFile)
		start := time.Now()
		_, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, bgHook(script, 1, 1))
		if err == nil || !strings.Contains(err.Error(), "BACKREST_READY_FD") {
			t.Fatalf("expected readiness timeout error, got %v", err)
		}
		if time.Since(start) > 4*time.Second {
			t.Fatalf("readiness timeout took too long: %v", time.Since(start))
		}
		if raw, readErr := os.ReadFile(pidFile); readErr == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil {
				if killErr := syscall.Kill(pid, 0); killErr == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatalf("timed-out process %d still running", pid)
				}
			}
		}
	})

	t.Run("LiveCtx cancel overlapping Exit does not double-signal or report premature exit", func(t *testing.T) {
		liveCtx, liveCancel := context.WithCancel(context.Background())
		trapCountFile := filepath.Join(t.TempDir(), "traps")
		script := fmt.Sprintf(`#!/bin/sh
trap 'echo term >> %q; exit 0' TERM
echo >&"$BACKREST_READY_FD"
while :; do sleep 0.05; done
`, trapCountFile)
		st, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER, LiveCtx: liveCtx}, bgHook(script, 5, 5))
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		liveCancel()
		// Wait until process has actually been stopped by LiveCtx watcher before calling Exit.
		select {
		case <-st.exited:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for LiveCtx cancel to stop process")
		}
		if err := h.Exit(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, bgHook(script, 5, 5), st); err != nil {
			t.Fatalf("Exit after LiveCtx cancel = %v, want nil", err)
		}
		if raw, err := os.ReadFile(trapCountFile); err == nil {
			lines := strings.Fields(string(raw))
			if len(lines) != 1 {
				t.Fatalf("expected exactly 1 SIGTERM delivery, got %d (%q)", len(lines), string(raw))
			}
		}
	})
}
