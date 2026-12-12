//go:build !linux

package security

// MountRoot describes a mounted filesystem root.
type MountRoot struct {
	Path     string
	ReadOnly bool
}

// DetectMountRoots reports whether the process is running inside a Linux container.
func DetectMountRoots() (inContainer bool, roots []MountRoot, err error) {
	return false, nil, nil
}

// ParseMountInfo is a no-op stub on non-Linux platforms.
func ParseMountInfo(_ string) []MountRoot {
	return nil
}
