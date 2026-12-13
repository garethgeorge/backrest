//go:build linux

package security

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/unix"
)

// RunSandboxExec parses composable kernel sandbox options (--no-fork, --landlock,
// --ro/--rw/--rx), locks the calling OS thread, installs requested Landlock and
// seccomp-bpf restrictions, and replaces the process image with the target binary.
func RunSandboxExec(args []string) error {
	var noFork, useLandlock bool
	var roPaths, rwPaths, rxPaths []string
	var targetArgs []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			targetArgs = args[i+1:]
			break
		}
		switch arg {
		case "--no-fork":
			noFork = true
		case "--landlock":
			useLandlock = true
		case "--ro", "--rw", "--rx":
			if i+1 >= len(args) {
				return fmt.Errorf("missing path value for %s", arg)
			}
			i++
			switch arg {
			case "--ro":
				roPaths = append(roPaths, args[i])
			case "--rw":
				rwPaths = append(rwPaths, args[i])
			case "--rx":
				rxPaths = append(rxPaths, args[i])
			}
		default:
			return fmt.Errorf("unknown --sandbox-exec flag %q (use -- before target command)", arg)
		}
	}

	if len(targetArgs) == 0 || targetArgs[0] == "" {
		return fmt.Errorf("usage: --sandbox-exec [--no-fork] [--landlock] [--ro <path>] [--rw <path>] [--rx <path>] -- <command> [args...]")
	}
	if !noFork && !useLandlock {
		// Backwards compatibility when invoked directly as `--sandbox-exec -- <cmd>...`.
		noFork = true
	}

	targetPath, err := exec.LookPath(targetArgs[0])
	if err != nil {
		return fmt.Errorf("resolve target executable %q: %w", targetArgs[0], err)
	}
	rxPaths = append(rxPaths, targetPath)
	if resolved, err := filepath.EvalSymlinks(targetPath); err == nil && resolved != targetPath {
		rxPaths = append(rxPaths, resolved)
	}

	runtime.LockOSThread()
	if useLandlock && LandlockSupported() {
		if err := ApplyLandlock(LandlockConfig{
			RO: roPaths,
			RW: rwPaths,
			RX: rxPaths,
		}); err != nil {
			runtime.UnlockOSThread()
			return err
		}
	}
	if noFork && SeccompSupported() {
		if err := ApplyNoForkSeccomp(); err != nil {
			runtime.UnlockOSThread()
			return err
		}
	}
	return unix.Exec(targetPath, targetArgs, os.Environ())
}
