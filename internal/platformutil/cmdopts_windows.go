//go:build windows
// +build windows

package platformutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole            = kernel32.NewProc("AttachConsole")
	procFreeConsole              = kernel32.NewProc("FreeConsole")
	procGenerateConsoleCtrlEvent = kernel32.NewProc("GenerateConsoleCtrlEvent")

	// A process can be attached to a single console at a time, so concurrent
	// cancellations must take turns.
	consoleMu sync.Mutex
)

func SetPlatformOptions(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	if cmd.Cancel == nil {
		// Not created with exec.CommandContext; setting cmd.Cancel would cause
		// cmd.Start to fail. Leave WaitDelay untouched as well.
		return
	}
	// The default cmd.Cancel is TerminateProcess, which gives restic no chance
	// to remove its repo lock. Run the subprocess in its own process group so
	// that it, and not backrest, can be sent a CTRL_BREAK_EVENT, which Go
	// programs receive as os.Interrupt.
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		if err := sendCtrlBreak(cmd.Process.Pid); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = GracefulCancelTimeout
	}
}

// SetPlatformOptionsKillGroup configures cmd so context cancellation signals
// the subprocess's process group. On Windows, SetPlatformOptions already runs
// the subprocess in a new process group and sends CTRL_BREAK_EVENT to it.
func SetPlatformOptionsKillGroup(cmd *exec.Cmd) {
	SetPlatformOptions(cmd)
}

// sendCtrlBreak sends a CTRL_BREAK_EVENT to the process group led by pid. The
// event only reaches processes that share a console with the caller. Release
// builds of backrest are GUI programs without a console, in which case the
// subprocess has its own hidden one that must be attached to first.
func sendCtrlBreak(pid int) error {
	consoleMu.Lock()
	defer consoleMu.Unlock()

	if r, _, err := procAttachConsole.Call(uintptr(pid)); r != 0 {
		defer procFreeConsole.Call()
	} else if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		// ERROR_ACCESS_DENIED means backrest already has a console, which the
		// subprocess inherited.
		return fmt.Errorf("attach to console of process %d: %w", pid, err)
	}
	if r, _, err := procGenerateConsoleCtrlEvent.Call(syscall.CTRL_BREAK_EVENT, uintptr(pid)); r == 0 {
		return fmt.Errorf("send CTRL_BREAK_EVENT to process %d: %w", pid, err)
	}
	return nil
}
