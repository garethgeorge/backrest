package security

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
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
		if !p.Allows(CapNotificationHooks) || !p.Allows(CapDockerRead) {
			t.Fatalf("expected hardened to allow notification_hooks and docker_read")
		}
		for _, denied := range []Capability{
			CapCommandHooks,
			CapDockerWrite,
			CapRunCommand,
			CapUnrestrictedFlags,
			CapUnsandboxedExec,
			CapSubprocessBackends,
			CapUnrestrictedEnv,
			CapFileSecrets,
			CapSystemPaths,
			CapUnmountedPaths,
		} {
			if p.Allows(denied) {
				t.Fatalf("expected hardened to deny %q", denied)
			}
		}
	})

	t.Run("strict profile denies all capabilities", func(t *testing.T) {
		p, err := NewPolicy(Config{Profile: "strict", DetectMounts: noMounts})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		for _, denied := range allCapabilities {
			if p.Allows(denied) {
				t.Fatalf("expected strict to deny %q", denied)
			}
		}
	})

	t.Run("allow and deny overrides", func(t *testing.T) {
		p, err := NewPolicy(Config{
			Profile:      "hardened",
			Allow:        []string{"docker_write", "run_command", "unrestricted_flags"},
			Deny:         []string{"notification_hooks"},
			DetectMounts: noMounts,
		})
		if err != nil {
			t.Fatalf("NewPolicy: %v", err)
		}
		if !p.Allows(CapDockerWrite) || !p.Allows(CapRunCommand) || !p.Allows(CapUnrestrictedFlags) {
			t.Fatal("expected Allow overrides to enable docker_write, run_command, unrestricted_flags")
		}
		if p.Allows(CapNotificationHooks) {
			t.Fatal("expected Deny override to disable notification_hooks")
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
	if err := p.CheckLocalRepoURI("rest:https://rest.example.com/repo"); err != nil {
		t.Fatalf("expected remote rest URI allowed: %v", err)
	}
	if err := p.CheckLocalRepoURI("sftp:user@host:/etc/repo"); !errors.Is(err, ErrPolicyViolation) || !strings.Contains(err.Error(), "subprocess_backends") {
		t.Fatalf("expected sftp URI rejected under hardened without subprocess_backends, got: %v", err)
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

func TestPolicy_FlagsEnvRepoAndCompatibility(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path layout test")
	}

	root := t.TempDir()
	restoreDir := filepath.Join(root, "restore")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(restoreDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	pHardened, err := NewPolicy(Config{
		Profile:       "hardened",
		AllowedPaths:  []string{dataDir, restoreDir},
		WritablePaths: []string{restoreDir},
		DetectMounts:  noMounts,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("flag allowlist enforces safe flags and returns PolicyError", func(t *testing.T) {
		safeFlags := []string{
			"--no-cache",
			"--compression max",
			"--pack-size=64",
			"-o s3.connections=8",
			"--option=b2.connections=4",
			"-o s3.layout=default",
			"-os3.bucket-lookup=path",
			"--option=s3.storage-class=STANDARD_IA",
			"-x",
			"-vv",
			"--exclude-caches",
			`--exclude "*.tmp"`,
			"--exclude=-leading-dash.tmp",
		}
		if err := pHardened.CheckRepoFlags(safeFlags); err != nil {
			t.Fatalf("expected safe repo flags allowed: %v", err)
		}
		if err := pHardened.CheckBackupFlags([]string{"--one-file-system", "--exclude-larger-than 100M"}); err != nil {
			t.Fatalf("expected safe backup flags allowed: %v", err)
		}

		badFlags := []string{
			"--password-command=whoami",
			"--password-command whoami",
			"--password-file=/etc/shadow",
			"-p /etc/shadow",
			"--files-from=/etc/passwd",
			"--exclude-file /etc/passwd",
			"--cacert=/tmp/ca.pem",
			"-o sftp.args='-o ProxyCommand=id'",
			"-o sftp.command=sh",
			"-o rclone.program=/bin/sh",
			"--option=b2.connections=4,s3.layout=default",
			"-o s3.unsafe-anonymous-auth=true",
			"-o s3.unknown=1",
			"-o s3.connections='8,sftp.command=sh'",
			"-o s3.region='us east'",
			"-o =8",
			"--exclude --password-command=id",
			"--tag -foo",
			"--exclude",
			"-o",
			"-r /etc/repo",
			"--unknown-flag",
		}
		for _, f := range badFlags {
			err := pHardened.CheckRepoFlags([]string{f})
			if err == nil {
				t.Fatalf("expected flag %q rejected under hardened", f)
			}
			var pe *PolicyError
			if !errors.Is(err, ErrPolicyViolation) || !errors.As(err, &pe) {
				t.Fatalf("flag %q error = %T (%v), want *PolicyError matching ErrPolicyViolation", f, err, err)
			}
			if pe.Capability != CapUnrestrictedFlags || !strings.Contains(pe.Error(), "unrestricted_flags") {
				t.Fatalf("flag %q error = %+v, expected hint for unrestricted_flags", f, pe)
			}
		}
	})

	t.Run("env allowlist restricts dangerous variables", func(t *testing.T) {
		safeEnv := []string{
			"AWS_ACCESS_KEY_ID=AKIA123",
			"AWS_SECRET_ACCESS_KEY=secret",
			"B2_ACCOUNT_ID=id",
			"RESTIC_COMPRESSION=max",
			"OPENDAL_BUCKET=mybucket",
			"OS_AUTH_URL=https://auth.example.com",
		}
		if err := pHardened.CheckRepoEnv(safeEnv); err != nil {
			t.Fatalf("expected safe env allowed: %v", err)
		}

		badEnv := []string{
			"RESTIC_PASSWORD_COMMAND=id",
			"RESTIC_PASSWORD_FILE=/etc/shadow",
			"RESTIC_REPOSITORY=/etc/repo",
			"RUSTIC_PASSWORD_COMMAND=id",
			"RUSTIC_USE_PROFILE=/tmp/p.toml",
			"AWS_SHARED_CREDENTIALS_FILE=/root/.aws/creds",
			"GOOGLE_APPLICATION_CREDENTIALS=/etc/key.json",
			"LD_PRELOAD=/tmp/evil.so",
			"PATH=/tmp/bin",
			"OPENDAL_ROOT=/etc",
			"OPENDAL_CONFIG_PATH=/etc/cfg",
		}
		for _, e := range badEnv {
			err := pHardened.CheckRepoEnv([]string{e})
			if !errors.Is(err, ErrPolicyViolation) {
				t.Fatalf("expected env %q rejected with ErrPolicyViolation, got %v", e, err)
			}
			if !strings.Contains(err.Error(), "unrestricted_env") {
				t.Fatalf("expected hint for unrestricted_env in %v", err)
			}
		}
	})

	t.Run("CheckRepo handles sftp, rclone, opendal:s3, and opendal:fs, and keeps unrestricted_flags, subprocess_backends, and unsandboxed_exec independent", func(t *testing.T) {
		for _, uri := range []string{"sftp:user@host:/repo", "rclone:remote:path"} {
			err := pHardened.CheckRepo(&v1.Repo{Id: "r", Uri: uri})
			var pe *PolicyError
			if !errors.Is(err, ErrPolicyViolation) || !errors.As(err, &pe) || pe.Capability != CapSubprocessBackends {
				t.Fatalf("expected %q denied without subprocess_backends, got %v", uri, err)
			}
		}

		if err := pHardened.CheckRepo(&v1.Repo{Id: "s3", Uri: "opendal:s3", Env: []string{"OPENDAL_BUCKET=b"}}); err != nil {
			t.Fatalf("expected opendal:s3 allowed: %v", err)
		}

		if err := pHardened.CheckRepo(&v1.Repo{Id: "fs-bad", Uri: "opendal:fs", Env: []string{"OPENDAL_ROOT=/etc"}}); !errors.Is(err, ErrPolicyViolation) {
			t.Fatalf("expected opendal:fs with /etc rejected: %v", err)
		}

		if err := pHardened.CheckRepo(&v1.Repo{Id: "fs-noroot", Uri: "opendal:fs"}); !errors.Is(err, ErrPolicyViolation) {
			t.Fatalf("expected opendal:fs without OPENDAL_ROOT rejected: %v", err)
		}

		if err := pHardened.CheckRepo(&v1.Repo{
			Id:  "fs-ok",
			Uri: "opendal:fs",
			Env: []string{"OPENDAL_ROOT=" + filepath.Join(restoreDir, "rustic-repo")},
		}); err != nil {
			t.Fatalf("expected opendal:fs inside writableDir allowed: %v", err)
		}

		expectedDefaultSandboxPrefix := func(p *Policy) []string {
			want := []string{"/usr/local/bin/backrest", "--sandbox-exec"}
			if SeccompSupported() {
				want = append(want, "--no-fork")
			}
			if LandlockSupported() {
				want = append(want, "--landlock")
				for _, sd := range p.SecretDirs() {
					want = append(want, "--ro", sd)
				}
			}
			if !SeccompSupported() && !LandlockSupported() {
				return nil
			}
			return append(want, "--")
		}

		// With only unrestricted_flags enabled: custom CLI flags pass, kernel sandboxing remains active,
		// and subprocess-spawning repos (sftp/rclone) are still rejected.
		pFlagsOnly, err := NewPolicy(Config{
			Profile:        "hardened",
			Allow:          []string{string(CapUnrestrictedFlags)},
			SandboxBinPath: "/usr/local/bin/backrest",
			DetectMounts:   noMounts,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := pFlagsOnly.CheckRepoFlags([]string{"--cacert=/tmp/ca.pem"}); err != nil {
			t.Fatalf("expected custom CLI flags allowed with unrestricted_flags: %v", err)
		}
		if pref, want := pFlagsOnly.SandboxPrefix(), expectedDefaultSandboxPrefix(pFlagsOnly); !reflect.DeepEqual(pref, want) {
			t.Fatalf("SandboxPrefix with unrestricted_flags only = %v, want %v", pref, want)
		}
		for _, uri := range []string{"sftp:user@host:/repo", "rclone:remote:path"} {
			var pe *PolicyError
			err := pFlagsOnly.CheckRepo(&v1.Repo{Id: "subproc-denied", Uri: uri})
			if !errors.Is(err, ErrPolicyViolation) || !errors.As(err, &pe) || pe.Capability != CapSubprocessBackends {
				t.Fatalf("expected %q denied with unrestricted_flags only, got %v", uri, err)
			}
		}

		// With only subprocess_backends enabled: plain sftp/rclone pass, seccomp + Landlock remain active
		// for normal commands, and AllowFork omits --no-fork while keeping Landlock active.
		pSubprocOnly, err := NewPolicy(Config{
			Profile:        "hardened",
			Allow:          []string{string(CapSubprocessBackends)},
			SecretDirs:     []string{"/run/secrets"},
			SandboxBinPath: "/usr/local/bin/backrest",
			DetectMounts:   noMounts,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, uri := range []string{"sftp:user@host:/repo", "rclone:remote:path"} {
			if err := pSubprocOnly.CheckRepo(&v1.Repo{Id: "subproc-ok", Uri: uri}); err != nil {
				t.Fatalf("expected plain %q allowed with subprocess_backends: %v", uri, err)
			}
		}
		for _, bad := range [][]string{{"--password-command=id"}, {"-o sftp.args='-p 2222'"}} {
			var pe *PolicyError
			err := pSubprocOnly.CheckRepo(&v1.Repo{Id: "sftp-bad-flag", Uri: "sftp:user@host:/repo", Flags: bad})
			if !errors.Is(err, ErrPolicyViolation) || !errors.As(err, &pe) || pe.Capability != CapUnrestrictedFlags {
				t.Fatalf("expected flags %v rejected without unrestricted_flags, got %v", bad, err)
			}
		}
		forkPref := pSubprocOnly.BuildSandboxPrefix(SandboxSpec{
			AllowFork: true,
			ROPaths:   []string{"/data", "/data"},
			RWPaths:   []string{"/tmp/job"},
		})
		if LandlockSupported() {
			wantForkPref := []string{
				"/usr/local/bin/backrest", "--sandbox-exec", "--landlock",
				"--rw", "/tmp/job",
				"--ro", "/data",
				"--ro", "/run/secrets",
				"--",
			}
			if !reflect.DeepEqual(forkPref, wantForkPref) {
				t.Fatalf("BuildSandboxPrefix(AllowFork=true) = %v, want %v", forkPref, wantForkPref)
			}
		} else if len(forkPref) != 0 {
			t.Fatalf("expected empty forkPref without Landlock, got %v", forkPref)
		}
		noForkPref := pSubprocOnly.BuildSandboxPrefix(SandboxSpec{AllowFork: false})
		if SeccompSupported() && !slices.Contains(noForkPref, "--no-fork") {
			t.Fatalf("expected --no-fork when AllowFork=false, got %v", noForkPref)
		}

		// With unsandboxed_exec enabled: kernel sandbox is disabled, while subprocess_backends & flags remain gated.
		pUnsandboxed, err := NewPolicy(Config{
			Profile:        "hardened",
			Allow:          []string{string(CapUnsandboxedExec)},
			SandboxBinPath: "/usr/local/bin/backrest",
			DetectMounts:   noMounts,
		})
		if err != nil {
			t.Fatal(err)
		}
		if pref := pUnsandboxed.SandboxPrefix(); len(pref) != 0 {
			t.Fatalf("expected nil SandboxPrefix when unsandboxed_exec enabled, got %v", pref)
		}
		if err := pUnsandboxed.CheckRepo(&v1.Repo{Id: "sftp-still-gated", Uri: "sftp:user@host:/repo"}); !errors.Is(err, ErrPolicyViolation) {
			t.Fatalf("expected sftp still denied without subprocess_backends, got %v", err)
		}

		// subprocess_backends + unrestricted_flags permits sftp with custom -o sftp.args flags.
		pBoth, err := NewPolicy(Config{
			Profile:        "hardened",
			Allow:          []string{string(CapSubprocessBackends), string(CapUnrestrictedFlags)},
			SandboxBinPath: "/usr/local/bin/backrest",
			DetectMounts:   noMounts,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := pBoth.CheckRepo(&v1.Repo{
			Id:    "sftp-custom",
			Uri:   "sftp:user@host:/repo",
			Flags: []string{"-o sftp.args='-p 2222'"},
		}); err != nil {
			t.Fatalf("expected sftp with custom flags allowed when both capabilities enabled: %v", err)
		}
	})

	t.Run("CheckHardenedCompatibility identifies compatible vs incompatible configs", func(t *testing.T) {
		compatibleCfg := &v1.Config{
			Instance: "ok-box",
			Repos: []*v1.Repo{
				{
					Id:    "s3",
					Uri:   "s3:https://s3.example.com/bucket",
					Flags: []string{"--no-cache"},
					Env:   []string{"AWS_ACCESS_KEY_ID=abc", "AWS_SECRET_ACCESS_KEY=def"},
					Hooks: []*v1.Hook{
						{
							Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
							Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.invalid/hook"}},
						},
					},
				},
			},
			Plans: []*v1.Plan{
				{
					Id:          "p1",
					Repo:        "s3",
					Paths:       []string{dataDir},
					BackupFlags: []string{"--one-file-system"},
				},
			},
		}
		ok, reasons := CheckHardenedCompatibility(compatibleCfg, pHardened)
		if !ok || len(reasons) != 0 {
			t.Fatalf("expected compatible config to pass, got ok=%v reasons=%v", ok, reasons)
		}

		incompatibleCfg := &v1.Config{
			Instance: "bad-box",
			Repos: []*v1.Repo{
				{
					Id:    "sftp-repo",
					Uri:   "sftp:user@host:/repo",
					Flags: []string{"--password-command=id"},
				},
			},
			Plans: []*v1.Plan{
				{
					Id:    "p1",
					Repo:  "sftp-repo",
					Paths: []string{dataDir},
					Hooks: []*v1.Hook{
						{
							Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
							Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
						},
					},
				},
			},
		}
		ok, reasons = CheckHardenedCompatibility(incompatibleCfg, pHardened)
		if ok || len(reasons) < 2 {
			t.Fatalf("expected incompatible config to fail with multiple reasons, got ok=%v reasons=%v", ok, reasons)
		}
	})
}
