package restic

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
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

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	if codeErr, ok := err.(commandExitCodeError); ok {
		if c := codeErr.CommandExitCode(); c > 0 {
			return c
		}
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return extractExitCode(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, sub := range u.Unwrap() {
			if c := extractExitCode(sub); c > 0 {
				return c
			}
		}
	}
	return 0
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

	if c := extractExitCode(err); c > 0 {
		code = c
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

// ErrorMessageCollector captures up to outputBufferLimit bytes of CLI output for error reporting.
type ErrorMessageCollector struct {
	Output       *bytes.Buffer
	DroppedBytes int
}

func (e *ErrorMessageCollector) Write(p []byte) (int, error) {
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

// Fallback records p into the collector only if nothing has been captured yet.
func (e *ErrorMessageCollector) Fallback(p []byte) {
	if (e.Output == nil || e.Output.Len() == 0) && len(p) > 0 {
		_, _ = e.Write(p)
	}
}

func (e *ErrorMessageCollector) AddOutputToError(err error) error {
	if e.Output == nil || e.Output.Len() == 0 {
		return err
	}
	// Truncation can split a character, and operations with invalid UTF-8 cannot be saved.
	out := strings.ToValidUTF8(e.Output.String(), "\uFFFD")
	if e.DroppedBytes > 0 {
		out = fmt.Sprintf("%s\n... %d bytes truncated ...", out, e.DroppedBytes)
	}
	return &ErrorWithOutput{Err: err, Output: out, Code: extractExitCode(err)}
}

func (e *ErrorMessageCollector) AddCmdOutputToError(cmd *exec.Cmd, err error) error {
	return newCmdError(cmd, e.AddOutputToError(err))
}
