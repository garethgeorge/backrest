//go:build !linux || (!amd64 && !arm64)

package security

import "errors"

var errSeccompUnsupported = errors.New("seccomp no-fork sandbox is only supported on Linux amd64/arm64")

// SeccompSupported reports whether the OS/architecture supports Backrest's seccomp-bpf no-fork filter.
func SeccompSupported() bool {
	return false
}

// ApplyNoForkSeccomp is unsupported on this platform.
func ApplyNoForkSeccomp() error {
	return errSeccompUnsupported
}

// RunSandboxExec is unsupported on this platform.
func RunSandboxExec(_ []string) error {
	return errSeccompUnsupported
}
