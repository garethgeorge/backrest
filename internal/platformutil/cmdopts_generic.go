//go:build !windows
// +build !windows

package platformutil

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func SetPlatformOptions(cmd *exec.Cmd) {
	if cmd.Cancel == nil {
		// Not created with exec.CommandContext; setting cmd.Cancel would cause
		// cmd.Start to fail. Leave WaitDelay untouched as well.
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// Run the subprocess in its own process group so terminal SIGINT (Ctrl+C)
	// hits backrest only; backrest then delivers a single SIGINT to the
	// subprocess via cmd.Cancel instead of double-signaling it or killing its
	// transport children (e.g. ssh/rclone) before it can remove repo locks.
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = GracefulCancelTimeout
	}
}
