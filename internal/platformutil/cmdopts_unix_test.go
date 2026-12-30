//go:build !windows

package platformutil

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestSetPlatformOptionsUnix(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true")
	SetPlatformOptions(cmd)

	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatalf("expected SysProcAttr.Setpgid=true, got %+v", cmd.SysProcAttr)
	}
	if cmd.WaitDelay != GracefulCancelTimeout {
		t.Fatalf("expected WaitDelay=%v, got %v", GracefulCancelTimeout, cmd.WaitDelay)
	}
	if GracefulCancelTimeout != 5*time.Second {
		t.Fatalf("expected GracefulCancelTimeout=5s, got %v", GracefulCancelTimeout)
	}
	if cmd.Cancel == nil {
		t.Fatal("expected cmd.Cancel to be set for CommandContext")
	}

	noCtx := exec.Command("true")
	SetPlatformOptions(noCtx)
	if noCtx.Cancel != nil {
		t.Fatal("expected cmd.Cancel to stay nil for exec.Command without context")
	}

	kg, kgNoCtx := exec.CommandContext(context.Background(), "true"), exec.Command("true")
	SetPlatformOptionsKillGroup(kg)
	SetPlatformOptionsKillGroup(kgNoCtx)
	if kg.SysProcAttr == nil || !kg.SysProcAttr.Setpgid || kg.WaitDelay != GracefulCancelTimeout || kg.Cancel == nil || kgNoCtx.Cancel != nil {
		t.Fatalf("unexpected kill-group opts")
	}
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := exec.CommandContext(ctx, "/bin/sh", "-c", "sleep 30 & echo $! > '"+pidFile+"'; wait")
	SetPlatformOptionsKillGroup(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl) && pid == 0; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(string(bytes.TrimSpace(b)))
	}
	cancel()
	_ = c.Wait()
	for dl := time.Now().Add(2 * time.Second); pid > 1 && time.Now().Before(dl); time.Sleep(10 * time.Millisecond) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
	}
	if pid > 1 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	t.Fatalf("child pid %d still alive after group cancel", pid)
}
