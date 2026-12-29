package rustic

import (
	"errors"
	"fmt"
	"os/exec"
)

// CmdError indicates a failed rustic CLI invocation.
type CmdError struct {
	Command string
	Err     error
}

func (e *CmdError) Error() string {
	return fmt.Sprintf("command %q failed: %s", e.Command, e.Err.Error())
}

func (e *CmdError) Unwrap() error {
	return e.Err
}

func (e *CmdError) Is(target error) bool {
	_, ok := target.(*CmdError)
	return ok
}

func newCmdError(cmd *exec.Cmd, err error) *CmdError {
	shortCmd := cmd.String()
	if len(shortCmd) > 120 {
		shortCmd = shortCmd[:120] + "..."
	}
	return &CmdError{
		Command: shortCmd,
		Err:     err,
	}
}

// ErrorWithOutput wraps an error with captured CLI output.
type ErrorWithOutput struct {
	Err    error
	Output string
	Code   int
}

func (e *ErrorWithOutput) Error() string {
	if e.Output == "" {
		return e.Err.Error()
	}
	return fmt.Sprintf("%v\nOutput:\n%s", e.Err, e.Output)
}

func (e *ErrorWithOutput) CommandOutput() string {
	return e.Output
}

func (e *ErrorWithOutput) CommandExitCode() int {
	return e.Code
}

func (e *ErrorWithOutput) Unwrap() error {
	return e.Err
}

func (e *ErrorWithOutput) Is(target error) bool {
	_, ok := target.(*ErrorWithOutput)
	return ok
}

func exitCode(err error) (int, bool) {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	return 0, false
}
