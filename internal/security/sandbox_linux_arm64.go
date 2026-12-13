//go:build linux && arm64

package security

import "golang.org/x/sys/unix"

const seccompAuditArch = uint32(unix.AUDIT_ARCH_AARCH64)

var deniedLegacyForkSyscalls []uint32
