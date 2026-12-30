//go:build windows

package platformutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"testing"
	"time"
)

const helperDirEnv = "BACKREST_TEST_INTERRUPT_HELPER_DIR"

// TestInterruptHelper is the subprocess of TestCancelInterruptsSubprocess: it
// records that it was interrupted, as restic does when it removes its lock.
func TestInterruptHelper(t *testing.T) {
	dir := os.Getenv(helperDirEnv)
	if dir == "" {
		t.Skip("only runs as a subprocess")
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
		os.Exit(1)
	}
	select {
	case <-c:
		if err := os.WriteFile(filepath.Join(dir, "cleaned"), nil, 0o600); err != nil {
			os.Exit(1)
		}
		os.Exit(42)
	case <-time.After(30 * time.Second):
		os.Exit(1)
	}
}

func TestCancelInterruptsSubprocess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("find test binary: %v", err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestInterruptHelper$")
	cmd.Env = append(os.Environ(), helperDirEnv+"="+dir)
	SetPlatformOptions(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			cmd.Wait()
			t.Fatal("subprocess did not start in time")
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	err = cmd.Wait()
	if _, statErr := os.Stat(filepath.Join(dir, "cleaned")); statErr != nil {
		t.Fatalf("subprocess was killed before it could clean up: %v", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("expected exit code 42, got %v", err)
	}
}

func TestSetPlatformOptionsWithoutContext(t *testing.T) {
	cmd := exec.Command("cmd", "/c", "exit 0")
	SetPlatformOptions(cmd)
	if cmd.Cancel != nil {
		t.Fatal("expected cmd.Cancel to stay nil for exec.Command without context")
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}
}
