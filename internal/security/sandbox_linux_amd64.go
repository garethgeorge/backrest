//go:build linux && amd64

package security

import "golang.org/x/sys/unix"

const seccompAuditArch = uint32(unix.AUDIT_ARCH_X86_64)

var deniedLegacyForkSyscalls = []uint32{
	uint32(unix.SYS_FORK),
	uint32(unix.SYS_VFORK),
}
