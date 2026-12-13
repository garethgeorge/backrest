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

	case "landlock_io":
		roDir := os.Getenv("BACKREST_TEST_LL_RO")
		rwDir := os.Getenv("BACKREST_TEST_LL_RW")
		outDir := os.Getenv("BACKREST_TEST_LL_OUT")
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "os.Executable: %v\n", err)
			os.Exit(20)
		}
		runtime.LockOSThread()
		if err := ApplyLandlock(LandlockConfig{
			RO: []string{roDir},
			RW: []string{rwDir},
			RX: []string{exe},
		}); err != nil {
			fmt.Fprintf(os.Stderr, "ApplyLandlock error: %v\n", err)
			os.Exit(21)
		}

		// RO reads succeed.
		if data, err := os.ReadFile(filepath.Join(roDir, "data.txt")); err != nil || string(data) != "ro-content" {
			fmt.Fprintf(os.Stderr, "RO read failed: data=%q err=%v\n", string(data), err)
			os.Exit(22)
		}
		// RO writes/overwrites fail with EACCES.
		if err := os.WriteFile(filepath.Join(roDir, "evil.txt"), []byte("x"), 0644); !errors.Is(err, syscall.EACCES) {
			fmt.Fprintf(os.Stderr, "RO create expected EACCES, got %v\n", err)
			os.Exit(23)
		}
		if f, err := os.OpenFile(filepath.Join(roDir, "data.txt"), os.O_WRONLY, 0); !errors.Is(err, syscall.EACCES) {
			if f != nil {
				_ = f.Close()
			}
			fmt.Fprintf(os.Stderr, "RO write expected EACCES, got %v\n", err)
			os.Exit(24)
		}
		// Outside reads and writes fail with EACCES.
		if _, err := os.ReadFile(filepath.Join(outDir, "secret.txt")); !errors.Is(err, syscall.EACCES) {
			fmt.Fprintf(os.Stderr, "outside read expected EACCES, got %v\n", err)
			os.Exit(25)
		}
		if err := os.WriteFile(filepath.Join(outDir, "evil.txt"), []byte("x"), 0644); !errors.Is(err, syscall.EACCES) {
			fmt.Fprintf(os.Stderr, "outside write expected EACCES, got %v\n", err)
			os.Exit(26)
		}
		// RW create, write, truncate, symlink, rename, mkdir, delete succeed.
		rwFile := filepath.Join(rwDir, "file.txt")
		if err := os.WriteFile(rwFile, []byte("hello world"), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "RW write failed: %v\n", err)
			os.Exit(27)
		}
		if err := os.Truncate(rwFile, 5); err != nil {
			fmt.Fprintf(os.Stderr, "RW truncate failed: %v\n", err)
			os.Exit(28)
		}
		if err := os.Symlink("file.txt", filepath.Join(rwDir, "link.txt")); err != nil {
			fmt.Fprintf(os.Stderr, "RW symlink failed: %v\n", err)
			os.Exit(29)
		}
		renamed := filepath.Join(rwDir, "renamed.txt")
		if err := os.Rename(rwFile, renamed); err != nil {
			fmt.Fprintf(os.Stderr, "RW rename failed: %v\n", err)
			os.Exit(30)
		}
		if err := os.Mkdir(filepath.Join(rwDir, "sub"), 0755); err != nil {
			fmt.Fprintf(os.Stderr, "RW mkdir failed: %v\n", err)
			os.Exit(31)
		}
		if err := os.Remove(renamed); err != nil {
			fmt.Fprintf(os.Stderr, "RW remove failed: %v\n", err)
			os.Exit(32)
		}

		// Fork+exec a child process (no --no-fork) and verify Landlock is inherited.
		child := exec.Command(exe, "-test.run=^TestSandboxExecHelper$")
		child.Env = append(os.Environ(), sandboxHelperEnv+"=landlock_child")
		out, err := child.CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "child failed: %v\noutput:\n%s", err, string(out))
			os.Exit(33)
		}
		fmt.Printf("LANDLOCK_OK:%s", strings.TrimSpace(string(out)))
		os.Exit(0)

	case "landlock_child":
		roDir := os.Getenv("BACKREST_TEST_LL_RO")
		rwDir := os.Getenv("BACKREST_TEST_LL_RW")
		outDir := os.Getenv("BACKREST_TEST_LL_OUT")
		if _, err := os.ReadFile(filepath.Join(roDir, "data.txt")); err != nil {
			fmt.Fprintf(os.Stderr, "child RO read failed: %v\n", err)
			os.Exit(40)
		}
		if err := os.WriteFile(filepath.Join(rwDir, "from-child.txt"), []byte("ok"), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "child RW write failed: %v\n", err)
			os.Exit(41)
		}
		if err := os.WriteFile(filepath.Join(roDir, "child-evil.txt"), []byte("x"), 0644); !errors.Is(err, syscall.EACCES) {
			fmt.Fprintf(os.Stderr, "child RO write expected EACCES, got %v\n", err)
			os.Exit(42)
		}
		if _, err := os.ReadFile(filepath.Join(outDir, "secret.txt")); !errors.Is(err, syscall.EACCES) {
			fmt.Fprintf(os.Stderr, "child outside read expected EACCES, got %v\n", err)
			os.Exit(43)
		}
		fmt.Println("CHILD_INHERITED")
		os.Exit(0)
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

func TestApplyLandlock_EnforcesROAndRW(t *testing.T) {
	if !LandlockSupported() {
		t.Skip("Landlock not supported by running kernel")
	}

	root := t.TempDir()
	roDir := filepath.Join(root, "ro")
	rwDir := filepath.Join(root, "rw")
	outDir := filepath.Join(root, "outside")
	for _, d := range []string{roDir, rwDir, outDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roDir, "data.txt"), []byte("ro-content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "secret.txt"), []byte("top-secret"), 0644); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSandboxExecHelper$")
	cmd.Env = append(os.Environ(),
		sandboxHelperEnv+"=landlock_io",
		"BACKREST_TEST_LL_RO="+roDir,
		"BACKREST_TEST_LL_RW="+rwDir,
		"BACKREST_TEST_LL_OUT="+outDir,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("landlock helper failed: %v\noutput:\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "LANDLOCK_OK:CHILD_INHERITED") {
		t.Fatalf("expected LANDLOCK_OK:CHILD_INHERITED, got:\n%s", string(out))
	}
}

func TestRunSandboxExec_RealRestic_WithLandlock(t *testing.T) {
	if !LandlockSupported() {
		t.Skip("Landlock not supported by running kernel")
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	sourceDir := filepath.Join(root, "source")
	secretDir := filepath.Join(root, "secret")
	restoreTarget := filepath.Join(root, "restore-target")
	tmpDir := filepath.Join(root, "tmp")
	for _, d := range []string{repoDir, sourceDir, secretDir, restoreTarget, tmpDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "hello.txt"), []byte("hello landlock\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "secret.txt"), []byte("forbidden\n"), 0644); err != nil {
		t.Fatal(err)
	}

	runWithFlags := func(sandboxFlags []string, resticArgs ...string) (string, error) {
		fullArgs := append(append([]string{}, sandboxFlags...), "--", resticBin)
		fullArgs = append(fullArgs, resticArgs...)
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
			"TMPDIR="+tmpDir,
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Init succeeds with RW on repoDir and tmpDir.
	if out, err := runWithFlags(
		[]string{"--no-fork", "--landlock", "--rw", repoDir, "--rw", tmpDir},
		"--no-cache", "init",
	); err != nil {
		t.Fatalf("landlocked restic init failed: %v\noutput:\n%s", err, out)
	}

	// Backup of RO sourceDir succeeds.
	if out, err := runWithFlags(
		[]string{"--no-fork", "--landlock", "--rw", repoDir, "--rw", tmpDir, "--ro", sourceDir},
		"--no-cache", "backup", sourceDir,
	); err != nil {
		t.Fatalf("landlocked restic backup failed: %v\noutput:\n%s", err, out)
	}

	// Restore into empty RW restoreTarget succeeds.
	if out, err := runWithFlags(
		[]string{"--no-fork", "--landlock", "--rw", repoDir, "--rw", tmpDir, "--rw", restoreTarget},
		"--no-cache", "restore", "latest", "--target", restoreTarget,
	); err != nil {
		t.Fatalf("landlocked restic restore failed: %v\noutput:\n%s", err, out)
	}
	restoredFile := filepath.Join(restoreTarget, strings.TrimPrefix(sourceDir, string(filepath.Separator)), "hello.txt")
	if got, err := os.ReadFile(restoredFile); err != nil || string(got) != "hello landlock\n" {
		t.Fatalf("expected restored file at %q with hello landlock content, got %q err=%v", restoredFile, string(got), err)
	}

	// Backup of ungranted secretDir fails with permission denied (and never reads secret.txt).
	out, err := runWithFlags(
		[]string{"--no-fork", "--landlock", "--rw", repoDir, "--rw", tmpDir, "--ro", sourceDir},
		"--no-cache", "backup", secretDir,
	)
	if err == nil {
		t.Fatalf("expected backup of ungranted secretDir to fail under Landlock, output:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "permission denied") {
		t.Fatalf("expected permission denied on secretDir backup, got err=%v output:\n%s", err, out)
	}

	// Restore targeting RO sourceDir/evil is blocked by Landlock with permission denied.
	out, err = runWithFlags(
		[]string{"--no-fork", "--landlock", "--rw", repoDir, "--rw", tmpDir, "--ro", sourceDir},
		"--no-cache", "restore", "latest", "--target", filepath.Join(sourceDir, "evil"),
	)
	if err == nil {
		t.Fatalf("expected restore into RO sourceDir to fail under Landlock, output:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "permission denied") {
		t.Fatalf("expected permission denied on RO restore target, got err=%v output:\n%s", err, out)
	}
}
