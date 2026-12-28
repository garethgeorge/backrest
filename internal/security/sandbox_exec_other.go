//go:build !linux

package security

import "errors"

var errSandboxExecUnsupported = errors.New("--sandbox-exec is only supported on Linux")

// RunSandboxExec is unsupported on non-Linux platforms.
func RunSandboxExec(_ []string) error {
	return errSandboxExecUnsupported
}
