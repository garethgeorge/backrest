package rustic

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
)

const outputBufferLimit = 4096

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
}

func (e *ErrorWithOutput) Error() string {
	return fmt.Sprintf("%v\nOutput:\n%s", e.Err, e.Output)
}

func (e *ErrorWithOutput) CommandOutput() string {
	return e.Output
}

func (e *ErrorWithOutput) Unwrap() error {
	return e.Err
}

func (e *ErrorWithOutput) Is(target error) bool {
	_, ok := target.(*ErrorWithOutput)
	return ok
}

type errorMessageCollector struct {
	Output       *bytes.Buffer
	DroppedBytes int
}

func (e *errorMessageCollector) Write(p []byte) (int, error) {
	origLen := len(p)
	if e.Output == nil {
		e.Output = &bytes.Buffer{}
	}
	if e.Output.Len() >= outputBufferLimit {
		e.DroppedBytes += origLen
		return origLen, nil
	}
	remaining := outputBufferLimit - e.Output.Len()
	if origLen > remaining {
		e.DroppedBytes += origLen - remaining
		p = p[:remaining]
	}
	_, _ = e.Output.Write(p)
	return origLen, nil
}

func (e *errorMessageCollector) AddOutputToError(err error) error {
	if e.Output == nil || e.Output.Len() == 0 {
		return err
	}
	if e.DroppedBytes > 0 {
		return &ErrorWithOutput{
			Err:    err,
			Output: fmt.Sprintf("%s\n... %d bytes truncated ...", e.Output.String(), e.DroppedBytes),
		}
	}
	return &ErrorWithOutput{
		Err:    err,
		Output: e.Output.String(),
	}
}

func (e *errorMessageCollector) AddCmdOutputToError(cmd *exec.Cmd, err error) error {
	return newCmdError(cmd, e.AddOutputToError(err))
}

func exitCode(err error) (int, bool) {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	return 0, false
}
