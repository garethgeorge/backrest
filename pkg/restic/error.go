package restic

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
)

const outputBufferLimit = 1000

type CmdError struct {
	Command string
	Err     error
}

func (e *CmdError) Error() string {
	m := fmt.Sprintf("command %q failed: %s", e.Command, e.Err.Error())
	return m
}

func (e *CmdError) Unwrap() error {
	return e.Err
}

func (e *CmdError) Is(target error) bool {
	_, ok := target.(*CmdError)
	return ok
}

// newCmdError creates a new error indicating that running a command failed.
func newCmdError(cmd *exec.Cmd, err error) *CmdError {
	shortCmd := cmd.String()
	if len(shortCmd) > 100 {
		shortCmd = shortCmd[:100] + "..."
	}

	cerr := &CmdError{
		Command: shortCmd,
		Err:     err,
	}
	return cerr
}

type ErrorWithOutput struct {
	Err    error
	Output string
	Code   int // optional structured exit code (e.g. from restic JSON exit_error)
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

type commandOutputError interface {
	CommandOutput() string
}

type commandExitCodeError interface {
	CommandExitCode() int
}

// ExtractErrorDetails extracts a command exit code and clean human-readable
// error message from err. It reads the default exit code from *exec.ExitError,
// inspects any wrapped error implementing CommandOutput() string (such as
// restic or rustic ErrorWithOutput) via ParseErrorOutput (preferring a
// non-zero structured JSON exit_error code when present), and falls back to
// err.Error() when no command output is available.
func ExtractErrorDetails(err error) (code int, message string) {
	if err == nil {
		return 0, ""
	}

	var execExitErr *exec.ExitError
	if errors.As(err, &execExitErr) {
		if c := execExitErr.ExitCode(); c > 0 {
			code = c
		}
	}

	var codeErr commandExitCodeError
	if errors.As(err, &codeErr) {
		if c := codeErr.CommandExitCode(); c > 0 {
			code = c
		}
	}

	var outErr commandOutputError
	if errors.As(err, &outErr) {
		parsedCode, parsedMsg := ParseErrorOutput(outErr.CommandOutput())
		if parsedCode > 0 {
			code = parsedCode
		}
		if parsedMsg != "" {
			return code, parsedMsg
		}
	}

	return code, err.Error()
}

type errorMessageCollector struct {
	Output       *bytes.Buffer
	DroppedBytes int
}

func (e *errorMessageCollector) Write(p []byte) (int, error) {
	if e.Output == nil {
		e.Output = &bytes.Buffer{}
	}
	if e.Output.Len() >= outputBufferLimit {
		e.DroppedBytes += len(p)
		return len(p), nil
	}
	return e.Output.Write(p)
}

func (e *errorMessageCollector) AddOutputToError(err error) error {
	if e.Output == nil {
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
