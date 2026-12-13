//go:build !linux

package security

import "errors"

var errLandlockUnsupported = errors.New("landlock filesystem sandbox is only supported on Linux")

// LandlockConfig specifies path trees to permit when applying Linux Landlock confinement.
type LandlockConfig struct {
	RO []string
	RW []string
	RX []string
}

// LandlockABIVersion returns 0 on non-Linux platforms.
func LandlockABIVersion() int {
	return 0
}

// LandlockSupported reports whether the OS supports Landlock filesystem confinement.
func LandlockSupported() bool {
	return false
}

// ApplyLandlock is unsupported on non-Linux platforms.
func ApplyLandlock(_ LandlockConfig) error {
	return errLandlockUnsupported
}
