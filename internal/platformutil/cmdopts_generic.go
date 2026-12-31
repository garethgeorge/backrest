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
	setPlatformOptions(cmd, false)
}

// SetPlatformOptionsKillGroup configures cmd in its own process group and
// cancels the entire process group (-pid) with SIGTERM on context cancellation.
func SetPlatformOptionsKillGroup(cmd *exec.Cmd) {
	setPlatformOptions(cmd, true)
}

func setPlatformOptions(cmd *exec.Cmd, killGroup bool) {
	if cmd.Cancel == nil {
		// Not created with exec.CommandContext; setting cmd.Cancel would cause
		// cmd.Start to fail. Leave WaitDelay untouched as well.
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// Run the subprocess in its own process group so terminal SIGINT (Ctrl+C)
	// hits backrest only; backrest then delivers a single signal via cmd.Cancel.
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil || (killGroup && cmd.Process.Pid <= 1) {
			return os.ErrProcessDone
		}
		var err error
		if killGroup {
			err = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		} else {
			err = cmd.Process.Signal(os.Interrupt)
		}
		if err != nil {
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
