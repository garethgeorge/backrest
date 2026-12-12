package security

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
)

func noMounts() (bool, []MountRoot, error) {
	return false, nil, nil
}

func TestNewPolicy_ProfilesAndOverrides(t *testing.T) {
	t.Run("default empty profile is permissive", func(t *testing.T) {
		p, err := NewPolicy(Config{DetectMounts: noMounts})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		if p.Profile() != ProfilePermissive {
			t.Fatalf("Profile() = %q, want permissive", p.Profile())
		}
		for _, c := range allCapabilities {
			if !p.Allows(c) {
				t.Fatalf("expected permissive to allow %q", c)
			}
		}
	})

	t.Run("hardened profile capability defaults", func(t *testing.T) {
		p, err := NewPolicy(Config{Profile: "hardened", DetectMounts: noMounts})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		if !p.Allows(CapCommandHooks) || !p.Allows(CapNotificationHooks) || !p.Allows(CapDockerRead) {
			t.Fatalf("expected hardened to allow command_hooks, notification_hooks, docker_read")
		}
		for _, denied := range []Capability{CapDockerWrite, CapRunCommand, CapFileSecrets, CapSystemPaths, CapUnmountedPaths} {
			if p.Allows(denied) {
				t.Fatalf("expected hardened to deny %q", denied)
			}
		}
	})

	t.Run("strict profile denies all hooks", func(t *testing.T) {
		p, err := NewPolicy(Config{Profile: "strict", DetectMounts: noMounts})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		if !p.Allows(CapDockerRead) {
			t.Fatalf("expected strict to allow docker_read")
		}
		for _, denied := range []Capability{CapCommandHooks, CapNotificationHooks, CapDockerWrite, CapRunCommand, CapFileSecrets, CapSystemPaths, CapUnmountedPaths} {
			if p.Allows(denied) {
				t.Fatalf("expected strict to deny %q", denied)
			}
		}
	})

	t.Run("allow and deny overrides", func(t *testing.T) {
		p, err := NewPolicy(Config{
			Profile:      "hardened",
			Allow:        []string{"docker_write", "run_command"},
			Deny:         []string{"command_hooks"},
			DetectMounts: noMounts,
		})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		if !p.Allows(CapDockerWrite) || !p.Allows(CapRunCommand) {
			t.Fatal("expected Allow overrides to enable docker_write and run_command")
		}
		if p.Allows(CapCommandHooks) {
			t.Fatal("expected Deny override to disable command_hooks")
		}
	})

	t.Run("external config disables run_command unless allowed", func(t *testing.T) {
		p, err := NewPolicy(Config{
			Profile:            "permissive",
			ExternalConfigMode: true,
			DetectMounts:       noMounts,
		})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		if p.Allows(CapRunCommand) {
			t.Fatal("expected ExternalConfigMode to disable run_command by default")
		}

		pAllow, err := NewPolicy(Config{
			Profile:            "permissive",
			Allow:              []string{"run_command"},
			ExternalConfigMode: true,
			DetectMounts:       noMounts,
		})
		if err != nil {
			t.Fatalf("NewPolicy(allow): %v", err)
		}
		if !pAllow.Allows(CapRunCommand) {
			t.Fatal("expected explicit Allow=run_command to re-enable run_command in external config mode")
		}
	})

	t.Run("unknown profile or capability errors", func(t *testing.T) {
		if _, err := NewPolicy(Config{Profile: "bogus", DetectMounts: noMounts}); err == nil {
			t.Fatal("expected error for unknown profile")
		}
		if _, err := NewPolicy(Config{Allow: []string{"bogus"}, DetectMounts: noMounts}); err == nil {
			t.Fatal("expected error for unknown capability in Allow")
		}
		if _, err := NewPolicy(Config{Deny: []string{"bogus"}, DetectMounts: noMounts}); err == nil {
			t.Fatal("expected error for unknown capability in Deny")
		}
	})
}

func TestPolicy_PathRestrictionsAndExclusions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path layout test")
	}

	root := t.TempDir()
	internalParent := filepath.Join(root, "app")
	dataDir := filepath.Join(internalParent, "data")
	configDir := filepath.Join(internalParent, "config")
	userDir := filepath.Join(root, "userdata")
	restoreDir := filepath.Join(root, "restore")
	restoreSibling := filepath.Join(root, "restore2")
	for _, d := range []string{dataDir, configDir, userDir, restoreDir, restoreSibling} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	// Symlink escaping restoreDir to /etc
	escapeLink := filepath.Join(restoreDir, "escape")
	if err := os.Symlink("/etc", escapeLink); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink pointing to /etc/nonexistent-unit
	danglingLink := filepath.Join(restoreDir, "dangling")
	if err := os.Symlink("/etc/nonexistent-unit", danglingLink); err != nil {
		t.Fatal(err)
	}

	p, err := NewPolicy(Config{
		Profile:       "hardened",
		AllowedPaths:  []string{userDir, restoreDir},
		WritablePaths: []string{restoreDir},
		DeniedPaths:   []string{filepath.Join(userDir, "private")},
		InternalDirs:  []string{dataDir, configDir},
		DetectMounts:  noMounts,
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	// Allowed backup paths
	if err := p.CheckBackupPath(filepath.Join(userDir, "docs")); err != nil {
		t.Fatalf("expected userdata subpath allowed: %v", err)
	}
	// Denied sub-path overrides AllowedPaths
	if err := p.CheckBackupPath(filepath.Join(userDir, "private", "key")); err == nil {
		t.Fatal("expected DeniedPaths subpath to be rejected")
	}
	// Outside AllowedPaths
	if err := p.CheckBackupPath("/var/log"); err == nil {
		t.Fatal("expected unallowed path /var/log to be rejected")
	}
	// Default system exclusions & root
	for _, sysPath := range []string{"/", "/proc/1/environ", "/sys/kernel", "/dev/sda", "/run/secrets/token", "/etc/shadow", dataDir, internalParent} {
		if err := p.CheckBackupPath(sysPath); err == nil {
			t.Fatalf("expected system/internal path %q to be rejected", sysPath)
		}
	}

	// Writable checks
	if err := p.CheckWritablePath(filepath.Join(restoreDir, "out-2026")); err != nil {
		t.Fatalf("expected restore target under restoreDir to pass: %v", err)
	}
	if err := p.CheckWritablePath(restoreSibling); err == nil {
		t.Fatal("expected sibling prefix /restore2 to be rejected")
	}
	if err := p.CheckWritablePath(userDir); err == nil {
		t.Fatal("expected read-only userDir to fail writable check")
	}
	if err := p.CheckWritablePath(filepath.Join(escapeLink, "passwd")); err == nil {
		t.Fatal("expected symlink escape out of restoreDir to be rejected")
	}
	if err := p.CheckWritablePath(danglingLink); err == nil {
		t.Fatal("expected dangling symlink escape out of restoreDir to be rejected")
	}

	// Local vs remote repo URI checks
	if err := p.CheckLocalRepoURI("s3:https://s3.example.com/bucket"); err != nil {
		t.Fatalf("expected remote s3 URI allowed: %v", err)
	}
	if err := p.CheckLocalRepoURI("sftp:user@host:/etc/repo"); err != nil {
		t.Fatalf("expected remote sftp URI allowed: %v", err)
	}
	if err := p.CheckLocalRepoURI(filepath.Join(restoreDir, "repo")); err != nil {
		t.Fatalf("expected local repo under writable root allowed: %v", err)
	}
	if err := p.CheckLocalRepoURI("local:/etc/repo"); err == nil {
		t.Fatal("expected local:/etc/repo to be rejected")
	}
	if err := p.CheckLocalRepoURI("/etc/repo"); err == nil {
		t.Fatal("expected /etc/repo to be rejected")
	}

	// Browse filtering
	if !p.AllowsBrowseDir("/") {
		t.Fatal("expected '/' browseable when allowed paths exist underneath")
	}
	if p.AllowsBrowseDir("/proc") || p.AllowsBrowseDir(dataDir) {
		t.Fatal("expected /proc and internal dataDir not browseable")
	}
	if !p.AllowsBrowseEntry(userDir) {
		t.Fatal("expected userDir browse entry allowed")
	}
	if p.AllowsBrowseEntry(filepath.Join(userDir, "private")) {
		t.Fatal("expected explicitly denied subdir hidden from browse entries")
	}
	if p.AllowsBrowseEntry("/etc") {
		t.Fatal("expected unrelated /etc hidden when AllowedPaths is scoped")
	}
}

func TestPolicy_ContainerMountAutoScoping(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux container mount test")
	}

	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	userDir := filepath.Join(base, "userdata")
	restoreDir := filepath.Join(base, "restore")
	for _, d := range []string{dataDir, userDir, restoreDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	p, err := NewPolicy(Config{
		Profile:      "hardened",
		InternalDirs: []string{dataDir},
		DetectMounts: func() (bool, []MountRoot, error) {
			return true, []MountRoot{
				{Path: dataDir, ReadOnly: false},
				{Path: userDir, ReadOnly: true},
				{Path: restoreDir, ReadOnly: false},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	wantAllowed := []string{restoreDir, userDir}
	slices.Sort(wantAllowed)
	if !reflect.DeepEqual(p.AllowedPaths(), wantAllowed) {
		t.Fatalf("AllowedPaths() = %v, want %v", p.AllowedPaths(), wantAllowed)
	}
	if !reflect.DeepEqual(p.WritablePaths(), []string{restoreDir}) {
		t.Fatalf("WritablePaths() = %v, want [%s]", p.WritablePaths(), restoreDir)
	}

	if err := p.CheckBackupPath(filepath.Join(userDir, "file.txt")); err != nil {
		t.Fatalf("expected mounted userdata backup path allowed: %v", err)
	}
	if err := p.CheckBackupPath("/var/log"); err == nil {
		t.Fatal("expected unmounted container path /var/log rejected")
	}
	if err := p.CheckWritablePath(filepath.Join(userDir, "out")); err == nil {
		t.Fatal("expected read-only mount rejected for restore/write")
	}
	if err := p.CheckWritablePath(filepath.Join(restoreDir, "out")); err != nil {
		t.Fatalf("expected rw mount allowed for restore/write: %v", err)
	}

	// Container with zero writable user mounts rejects all writes
	pReadOnly, err := NewPolicy(Config{
		Profile:      "hardened",
		InternalDirs: []string{dataDir},
		DetectMounts: func() (bool, []MountRoot, error) {
			return true, []MountRoot{
				{Path: dataDir, ReadOnly: false},
				{Path: userDir, ReadOnly: true},
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pReadOnly.CheckWritablePath(filepath.Join(restoreDir, "out")); err == nil {
		t.Fatal("expected write rejected when container has zero rw user mounts")
	}
}

func TestPolicy_SecretFilePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix secret dir test")
	}
	credsDir := t.TempDir()
	extraDir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", credsDir)

	pPerm := PermissivePolicy()
	if err := pPerm.CheckSecretFilePath("/etc/shadow"); err != nil {
		t.Fatalf("permissive should allow any secret file path: %v", err)
	}

	pHardened, err := NewPolicy(Config{
		Profile:      "hardened",
		SecretDirs:   []string{extraDir},
		DetectMounts: noMounts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pHardened.CheckSecretFilePath(filepath.Join(credsDir, "pw")); err != nil {
		t.Fatalf("expected CREDENTIALS_DIRECTORY allowed: %v", err)
	}
	if err := pHardened.CheckSecretFilePath(filepath.Join(extraDir, "token")); err != nil {
		t.Fatalf("expected --secret-dirs allowed: %v", err)
	}
	if err := pHardened.CheckSecretFilePath("/etc/shadow"); err == nil {
		t.Fatal("expected /etc/shadow rejected for ${file:...} under hardened")
	}
}

func TestPolicy_RootInAllowedPathsDoesNotGrantSystemPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix root path test")
	}
	p, err := NewPolicy(Config{
		Profile:      "hardened",
		AllowedPaths: []string{"/"},
		DetectMounts: noMounts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.CheckBackupPath("/proc/self/environ"); err == nil {
		t.Fatal("expected --allowed-paths=/ not to grant /proc")
	}
	if err := p.CheckBackupPath("/"); err == nil {
		t.Fatal("expected '/' backup root still blocked without system_paths capability")
	}
}

func TestPolicy_ParentAllowedDoesNotBypassDefaultDeniedChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix /etc path test")
	}
	pBroad, err := NewPolicy(Config{
		Profile:      "hardened",
		AllowedPaths: []string{"/etc"},
		DetectMounts: noMounts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pBroad.CheckBackupPath("/etc/nginx"); err != nil {
		t.Fatalf("expected /etc/nginx allowed when /etc is in AllowedPaths: %v", err)
	}
	if err := pBroad.CheckBackupPath("/etc/shadow"); err == nil {
		t.Fatal("expected /etc/shadow still denied even when /etc is in AllowedPaths")
	}
	if pBroad.AllowsBrowseEntry("/etc/shadow") {
		t.Fatal("expected /etc/shadow hidden from browse entries when only /etc is in AllowedPaths")
	}

	pExplicit, err := NewPolicy(Config{
		Profile:      "hardened",
		AllowedPaths: []string{"/etc/shadow"},
		DetectMounts: noMounts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pExplicit.CheckBackupPath("/etc/shadow"); err != nil {
		t.Fatalf("expected explicit /etc/shadow in AllowedPaths to unlock it: %v", err)
	}
}
