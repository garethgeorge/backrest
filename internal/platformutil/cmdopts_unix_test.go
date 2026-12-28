//go:build !windows

package platformutil

import (
	"context"
	"os/exec"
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
}
