//go:build linux && (amd64 || arm64)

package security

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// SeccompSupported reports whether the OS/architecture supports Backrest's seccomp-bpf no-fork filter.
func SeccompSupported() bool {
	return true
}

// ApplyNoForkSeccomp installs a permanent seccomp-bpf filter on the calling thread
// (and any subsequently created threads or exec'd images) that allows OS thread
// creation (clone with CLONE_THREAD) while denying child process creation
// (fork, vfork, clone without CLONE_THREAD, ptrace) with EPERM, and returning ENOSYS
// for clone3 so runtimes fall back to clone.
func ApplyNoForkSeccomp() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl PR_SET_NO_NEW_PRIVS: %w", err)
	}

	const (
		seccompDataNrOffset   = 0
		seccompDataArchOffset = 4
		seccompDataArg0Offset = 16 // little-endian low 32 bits of args[0] (clone_flags)
	)

	allow := uint32(unix.SECCOMP_RET_ALLOW)
	retEperm := uint32(unix.SECCOMP_RET_ERRNO) | uint32(unix.EPERM)
	retEnosys := uint32(unix.SECCOMP_RET_ERRNO) | uint32(unix.ENOSYS)

	filters := []unix.SockFilter{
		// Verify architecture matches compile-time target.
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompDataArchOffset},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, Jf: 0, K: seccompAuditArch},
		{Code: unix.BPF_RET | unix.BPF_K, K: retEperm},
		// Load syscall number.
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompDataNrOffset},
		// Return ENOSYS for clone3 so libc/run-times fall back to clone where flags are inspectable.
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 0, Jf: 1, K: uint32(unix.SYS_CLONE3)},
		{Code: unix.BPF_RET | unix.BPF_K, K: retEnosys},
		// Deny ptrace.
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 0, Jf: 1, K: uint32(unix.SYS_PTRACE)},
		{Code: unix.BPF_RET | unix.BPF_K, K: retEperm},
	}

	for _, sc := range deniedLegacyForkSyscalls {
		filters = append(filters,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 0, Jf: 1, K: sc},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: retEperm},
		)
	}

	// For clone(2): allow only when CLONE_THREAD is set in flags (args[0]).
	filters = append(filters,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 0, Jf: 3, K: uint32(unix.SYS_CLONE)},
		unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompDataArg0Offset},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jt: 1, Jf: 0, K: uint32(unix.CLONE_THREAD)},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: retEperm},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: allow},
	)

	prog := unix.SockFprog{
		Len:    uint16(len(filters)),
		Filter: &filters[0],
	}
	err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0)
	runtime.KeepAlive(filters)
	if err != nil {
		return fmt.Errorf("prctl PR_SET_SECCOMP: %w", err)
	}
	return nil
}

// RunSandboxExec locks the current OS thread, installs the seccomp no-fork filter,
// and replaces the process image with args[0] (after optional "--" separator).
func RunSandboxExec(args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("usage: --sandbox-exec -- <command> [args...]")
	}
	targetPath, err := exec.LookPath(args[0])
	if err != nil {
		return fmt.Errorf("resolve target executable %q: %w", args[0], err)
	}

	runtime.LockOSThread()
	if err := ApplyNoForkSeccomp(); err != nil {
		runtime.UnlockOSThread()
		return err
	}
	return unix.Exec(targetPath, args, os.Environ())
}
