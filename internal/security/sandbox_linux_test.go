//go:build linux && (amd64 || arm64)

package security

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/garethgeorge/backrest/internal/resticinstaller"
)

const sandboxHelperEnv = "BACKREST_TEST_SANDBOX_HELPER"

func TestSandboxExecHelper(t *testing.T) {
	mode := os.Getenv(sandboxHelperEnv)
	if mode == "" {
		return
	}

	switch mode {
	case "gofork":
		runtime.LockOSThread()
		if err := ApplyNoForkSeccomp(); err != nil {
			fmt.Fprintf(os.Stderr, "ApplyNoForkSeccomp error: %v\n", err)
			os.Exit(10)
		}

		// Spawn concurrent goroutines to confirm runtime thread creation (CLONE_THREAD) works under seccomp.
		var wg sync.WaitGroup
		ch := make(chan int, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(v int) {
				defer wg.Done()
				ch <- v * 2
			}(i)
		}
		wg.Wait()
		close(ch)

		// Attempt to fork a child process via /bin/true (or /usr/bin/env): must fail with EPERM.
		cmd := exec.Command("/bin/true")
		if _, err := os.Stat("/bin/true"); err != nil {
			cmd = exec.Command("sh", "-c", "true")
		}
		err := cmd.Run()
		if err == nil {
			fmt.Fprintln(os.Stderr, "UNEXPECTED_SUCCESS: child process ran under no-fork seccomp")
			os.Exit(11)
		}
		if !errors.Is(err, syscall.EPERM) {
			fmt.Fprintf(os.Stderr, "WRONG_ERR: expected EPERM, got %T (%v)\n", err, err)
			os.Exit(12)
		}
		fmt.Println("BLOCKED_EPERM")
		os.Exit(0)

	case "exec":
		var cmdArgs []string
		if err := json.Unmarshal([]byte(os.Getenv("BACKREST_TEST_SANDBOX_ARGS")), &cmdArgs); err != nil {
			fmt.Fprintf(os.Stderr, "unmarshal args: %v\n", err)
			os.Exit(13)
		}
		if err := RunSandboxExec(cmdArgs); err != nil {
			fmt.Fprintf(os.Stderr, "RunSandboxExec failed: %v\n", err)
			os.Exit(14)
		}
	default:
		os.Exit(15)
	}
}

func TestApplyNoForkSeccomp_AllowsThreadsBlocksFork(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSandboxExecHelper$")
	cmd.Env = append(os.Environ(), sandboxHelperEnv+"=gofork")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\noutput:\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "BLOCKED_EPERM") {
		t.Fatalf("expected BLOCKED_EPERM in output, got:\n%s", string(out))
	}
}

func TestRunSandboxExec_RealRestic(t *testing.T) {
	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "repo")
	runSandboxedRestic := func(resticArgs ...string) (string, error) {
		fullArgs := append([]string{"--", resticBin}, resticArgs...)
		encoded, err := json.Marshal(fullArgs)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^TestSandboxExecHelper$")
		cmd.Env = append(os.Environ(),
			sandboxHelperEnv+"=exec",
			"BACKREST_TEST_SANDBOX_ARGS="+string(encoded),
			"RESTIC_PASSWORD=test-sandbox-pw",
			"RESTIC_REPOSITORY="+repoDir,
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Normal multi-threaded restic operations succeed inside the seccomp no-fork sandbox.
	if out, err := runSandboxedRestic("--no-cache", "init"); err != nil {
		t.Fatalf("sandboxing restic init failed: %v\noutput:\n%s", err, out)
	}
	if out, err := runSandboxedRestic("--no-cache", "snapshots", "--json"); err != nil {
		t.Fatalf("sandboxing restic snapshots failed: %v\noutput:\n%s", err, out)
	}

	// Any attempt by restic to fork a child process via --password-command fails with EPERM.
	out, err := runSandboxedRestic("--no-cache", "--password-command=echo pwned", "snapshots")
	if err == nil {
		t.Fatalf("expected restic --password-command to fail under no-fork sandbox, output:\n%s", out)
	}
	lowerOut := strings.ToLower(out)
	if !strings.Contains(lowerOut, "operation not permitted") {
		t.Fatalf("expected 'operation not permitted' (EPERM) from sandboxed fork, got err=%v output:\n%s", err, out)
	}
}
