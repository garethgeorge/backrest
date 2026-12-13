//go:build linux

package security

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

var errLandlockUnsupported = errors.New("landlock filesystem sandbox is not supported by this kernel")

// LandlockConfig specifies path trees to permit when applying Linux Landlock confinement.
type LandlockConfig struct {
	RO []string // read-only paths (files & directories)
	RW []string // read-write paths (without execute permission)
	RX []string // read + execute paths (binaries and shared libraries)
}

var (
	landlockABIOnce sync.Once
	landlockABI     int
)

// LandlockABIVersion returns the supported Linux Landlock ABI version, or 0 if unavailable.
func LandlockABIVersion() int {
	landlockABIOnce.Do(func() {
		v, _, errno := unix.Syscall(
			unix.SYS_LANDLOCK_CREATE_RULESET,
			0,
			0,
			uintptr(unix.LANDLOCK_CREATE_RULESET_VERSION),
		)
		if errno == 0 && v > 0 {
			landlockABI = int(v)
		}
	})
	return landlockABI
}

// LandlockSupported reports whether the running Linux kernel supports Landlock.
func LandlockSupported() bool {
	return LandlockABIVersion() > 0
}

const (
	landlockV1Access = uint64(
		unix.LANDLOCK_ACCESS_FS_EXECUTE |
			unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
			unix.LANDLOCK_ACCESS_FS_READ_FILE |
			unix.LANDLOCK_ACCESS_FS_READ_DIR |
			unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
			unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
			unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
			unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
			unix.LANDLOCK_ACCESS_FS_MAKE_REG |
			unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
			unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
			unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
			unix.LANDLOCK_ACCESS_FS_MAKE_SYM,
	)

	// Access rights valid on non-directory inodes (regular files, devices, sockets, FIFOs).
	landlockFileMask = uint64(
		unix.LANDLOCK_ACCESS_FS_EXECUTE |
			unix.LANDLOCK_ACCESS_FS_READ_FILE |
			unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
			unix.LANDLOCK_ACCESS_FS_TRUNCATE,
	)
)

var (
	defaultLandlockRXPaths = []string{
		"/usr",
		"/lib",
		"/lib64",
		"/bin",
		"/sbin",
		"/nix/store",
		"/run/current-system",
	}

	defaultLandlockROPaths = []string{
		"/etc/ssl",
		"/etc/ca-certificates",
		"/etc/pki",
		"/etc/resolv.conf",
		"/etc/hosts",
		"/etc/nsswitch.conf",
		"/etc/services",
		"/etc/protocols",
		"/etc/localtime",
		"/etc/passwd",
		"/etc/group",
		"/proc/self",
		"/proc/sys/net",
		"/proc/sys/kernel",
		"/proc/cpuinfo",
		"/proc/meminfo",
		"/proc/stat",
		"/proc/filesystems",
		"/proc/mounts",
		"/sys/fs/cgroup",
		"/sys/devices/system/cpu",
		"/dev/zero",
		"/dev/urandom",
		"/dev/random",
	}

	defaultLandlockRWPaths = []string{
		"/dev/null",
	}
)

// ApplyLandlock installs a permanent Linux Landlock filesystem ruleset on the
// calling thread (and any child processes or exec'd images) restricting access
// to minimal OS runtime paths plus cfg.RX, cfg.RO, and cfg.RW.
func ApplyLandlock(cfg LandlockConfig) error {
	abi := LandlockABIVersion()
	if abi <= 0 {
		return errLandlockUnsupported
	}

	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl PR_SET_NO_NEW_PRIVS: %w", err)
	}

	handledFS := landlockV1Access
	if abi >= 2 {
		handledFS |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		handledFS |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}

	// Keep 8-byte v1 struct layout so creation succeeds across kernels 5.13 through 6.14+.
	attr := struct {
		handledAccessFS uint64
	}{
		handledAccessFS: handledFS,
	}
	rFd, _, errno := unix.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	rulesetFd := int(rFd)
	defer unix.Close(rulesetFd)

	roMask := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_READ_DIR) & handledFS
	rxMask := (roMask | uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE)) & handledFS
	rwMask := handledFS &^ uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE)

	addRule := func(rawPath string, dirMask uint64, ignoreRuntimeErrs bool) error {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			return nil
		}
		fd, err := unix.Open(p, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
				return nil
			}
			if ignoreRuntimeErrs && (errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.ELOOP)) {
				return nil
			}
			return fmt.Errorf("open landlock path %q: %w", p, err)
		}
		defer unix.Close(fd)

		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			if ignoreRuntimeErrs && (errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)) {
				return nil
			}
			return fmt.Errorf("fstat landlock path %q: %w", p, err)
		}

		access := dirMask
		if (st.Mode & unix.S_IFMT) != unix.S_IFDIR {
			access &= landlockFileMask
		}
		if access == 0 {
			return nil
		}

		rule := unix.LandlockPathBeneathAttr{
			Allowed_access: access,
			Parent_fd:      int32(fd),
		}
		_, _, addErr := unix.Syscall6(
			unix.SYS_LANDLOCK_ADD_RULE,
			uintptr(rulesetFd),
			uintptr(unix.LANDLOCK_RULE_PATH_BENEATH),
			uintptr(unsafe.Pointer(&rule)),
			0,
			0,
			0,
		)
		runtime.KeepAlive(&rule)
		if addErr != 0 {
			return fmt.Errorf("landlock_add_rule %q: %w", p, addErr)
		}
		return nil
	}

	addAll := func(paths []string, mask uint64, ignoreRuntimeErrs bool) error {
		for _, p := range paths {
			if err := addRule(p, mask, ignoreRuntimeErrs); err != nil {
				return err
			}
		}
		return nil
	}

	if err := addAll(defaultLandlockRXPaths, rxMask, true); err != nil {
		return err
	}
	if err := addAll(defaultLandlockROPaths, roMask, true); err != nil {
		return err
	}
	if err := addAll(defaultLandlockRWPaths, rwMask, true); err != nil {
		return err
	}
	if err := addAll(cfg.RX, rxMask, false); err != nil {
		return err
	}
	if err := addAll(cfg.RO, roMask, false); err != nil {
		return err
	}
	if err := addAll(cfg.RW, rwMask, false); err != nil {
		return err
	}

	if _, _, restrictErr := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rulesetFd), 0, 0); restrictErr != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", restrictErr)
	}
	return nil
}
