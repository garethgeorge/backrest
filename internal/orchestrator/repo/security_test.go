package repo

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/security"
	"github.com/garethgeorge/backrest/pkg/restic"
)

func TestRepoOrchestrator_SecurityPolicyEnforcement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path layout test")
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary: %v", err)
	}

	root := t.TempDir()
	allowedDir := filepath.Join(root, "allowed")
	writableDir := filepath.Join(root, "writable")
	outsideDir := filepath.Join(root, "outside")
	for _, d := range []string{allowedDir, writableDir, outsideDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	pol, err := security.NewPolicy(security.Config{
		Profile:       "hardened",
		AllowedPaths:  []string{allowedDir, writableDir},
		WritablePaths: []string{writableDir},
		DetectMounts:  func() (bool, []security.MountRoot, error) { return false, nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{Instance: "repo-sec-test"}
	reg := NewEngineRegistry().
		Register(EngineRestic, EngineConfig{BinPath: resticBin}).
		Register(EngineRustic, EngineConfig{BinPath: resticBin}).
		WithSecurityPolicy(pol)

	t.Run("rejects unsafe repos at construction time", func(t *testing.T) {
		badRepos := []*v1.Repo{
			{Id: "sftp", Uri: "sftp:user@host:/repo", Password: "pw"},
			{Id: "outside-local", Uri: filepath.Join(outsideDir, "repo"), Password: "pw"},
			{Id: "bad-flag", Uri: filepath.Join(writableDir, "r1"), Password: "pw", Flags: []string{"--password-command=id"}},
			{Id: "bad-env", Uri: filepath.Join(writableDir, "r2"), Password: "pw", Env: []string{"RESTIC_PASSWORD_COMMAND=id"}},
			{Id: "opendal-fs-bad", Uri: "opendal:fs", Password: "pw", Engine: v1.Repo_ENGINE_RUSTIC, Env: []string{"OPENDAL_ROOT=" + outsideDir}},
		}
		for _, r := range badRepos {
			if _, err := reg.NewRepoOrchestrator(cfg, r); !errors.Is(err, security.ErrPolicyViolation) {
				t.Fatalf("repo %q: expected ErrPolicyViolation, got %v", r.Id, err)
			}
		}

		// Secret expansion injecting a disallowed flag is caught post-expansion.
		t.Setenv("TEST_INJECTED_FLAG", "--password-command=whoami")
		if _, err := reg.NewRepoOrchestrator(cfg, &v1.Repo{
			Id:       "secret-flag-inj",
			Uri:      filepath.Join(writableDir, "r3"),
			Password: "pw",
			Flags:    []string{"${TEST_INJECTED_FLAG}"},
		}); !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("expected secret-expanded disallowed flag rejected, got %v", err)
		}
	})

	repoPath := filepath.Join(writableDir, "valid-repo")
	validRepo := &v1.Repo{
		Id:       "valid-repo",
		Uri:      repoPath,
		Password: "pw",
		Flags:    []string{"--no-cache"},
	}
	rorch, err := reg.NewRepoOrchestrator(cfg, validRepo)
	if err != nil {
		t.Fatalf("NewRepoOrchestrator(validRepo): %v", err)
	}

	t.Run("Backup enforces CheckBackupPath and CheckBackupFlags", func(t *testing.T) {
		_, err := rorch.Backup(context.Background(), &v1.Plan{
			Id: "p-bad-path",
		}, []string{outsideDir}, true, nil)
		if !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("Backup outside AllowedPaths: expected ErrPolicyViolation, got %v", err)
		}

		_, err = rorch.Backup(context.Background(), &v1.Plan{
			Id:          "p-bad-flag",
			BackupFlags: []string{"--files-from=/etc/passwd"},
		}, []string{allowedDir}, true, nil)
		if !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("Backup with disallowed flag: expected ErrPolicyViolation, got %v", err)
		}
	})

	t.Run("Restore enforces WritablePaths and Lstat TOCTOU check", func(t *testing.T) {
		if _, err := rorch.Restore(context.Background(), strings.Repeat("a", 64), "/", filepath.Join(allowedDir, "ro-target"), nil); !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("Restore to read-only allowedDir: expected ErrPolicyViolation, got %v", err)
		}

		existingTarget := filepath.Join(writableDir, "existing-dir")
		if err := os.MkdirAll(existingTarget, 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := rorch.Restore(context.Background(), strings.Repeat("a", 64), "/", existingTarget, nil); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("Restore to existing dir: expected already exists error, got %v", err)
		}

		danglingTarget := filepath.Join(writableDir, "dangling-link")
		if err := os.Symlink(filepath.Join(writableDir, "nonexistent"), danglingTarget); err != nil {
			t.Fatal(err)
		}
		if _, err := rorch.Restore(context.Background(), strings.Repeat("a", 64), "/", danglingTarget, nil); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("Restore to dangling symlink: expected already exists error, got %v", err)
		}
	})

	t.Run("RunCommand denied under hardened", func(t *testing.T) {
		var buf bytes.Buffer
		if err := rorch.RunCommand(context.Background(), "snapshots", &buf); !errors.Is(err, security.ErrPolicyViolation) {
			t.Fatalf("RunCommand: expected ErrPolicyViolation, got %v", err)
		}
	})
}

type recordingRepoClient struct {
	lastOpts CommandOpts
}

func (c *recordingRepoClient) record(opts ...Option) { c.lastOpts = ResolveOptions(opts...) }
func (c *recordingRepoClient) Exists(_ context.Context, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Config(_ context.Context, opts ...Option) (restic.RepoConfig, error) {
	c.record(opts...)
	return restic.RepoConfig{}, nil
}
func (c *recordingRepoClient) Init(_ context.Context, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Snapshots(_ context.Context, opts ...Option) ([]*restic.Snapshot, error) {
	c.record(opts...)
	return nil, nil
}
func (c *recordingRepoClient) Backup(_ context.Context, _ []string, _ func(*restic.BackupProgressEntry), opts ...Option) (*restic.BackupProgressEntry, error) {
	c.record(opts...)
	return &restic.BackupProgressEntry{}, nil
}
func (c *recordingRepoClient) ListDirectory(_ context.Context, _, _ string, opts ...Option) ([]*restic.LsEntry, error) {
	c.record(opts...)
	return nil, nil
}
func (c *recordingRepoClient) Forget(_ context.Context, _ *restic.RetentionPolicy, opts ...Option) (*restic.ForgetResult, error) {
	c.record(opts...)
	return &restic.ForgetResult{}, nil
}
func (c *recordingRepoClient) ForgetSnapshot(_ context.Context, _ string, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Prune(_ context.Context, _ io.Writer, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Check(_ context.Context, _ io.Writer, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Restore(_ context.Context, _, _ string, _ func(*restic.RestoreProgressEntry), opts ...Option) (*restic.RestoreProgressEntry, error) {
	c.record(opts...)
	return &restic.RestoreProgressEntry{}, nil
}
func (c *recordingRepoClient) Dump(_ context.Context, _, _ string, _ io.Writer, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Stats(_ context.Context, opts ...Option) (*restic.RepoStats, error) {
	c.record(opts...)
	return &restic.RepoStats{}, nil
}
func (c *recordingRepoClient) AddTags(_ context.Context, _, _ []string, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) Unlock(_ context.Context, opts ...Option) error {
	c.record(opts...)
	return nil
}
func (c *recordingRepoClient) GenericCommand(_ context.Context, _ []string, opts ...Option) error {
	c.record(opts...)
	return nil
}

func hasFlagPair(args []string, flag, val string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == val {
			return true
		}
	}
	return false
}

func TestSandboxedRepoClient_PerOperationPrefixes(t *testing.T) {
	if !security.SeccompSupported() && !security.LandlockSupported() {
		t.Skip("sandbox prefix tests require Linux seccomp and/or Landlock")
	}

	root := t.TempDir()
	allowedDir := filepath.Join(root, "allowed")
	writableDir := filepath.Join(root, "writable")
	restoreTarget := filepath.Join(writableDir, "restore-target")
	for _, d := range []string{allowedDir, writableDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	pol, err := security.NewPolicy(security.Config{
		Profile:        "hardened",
		Allow:          []string{string(security.CapSubprocessBackends)},
		AllowedPaths:   []string{allowedDir, writableDir},
		WritablePaths:  []string{writableDir},
		SandboxBinPath: "/usr/local/bin/backrest",
		DetectMounts:   func() (bool, []security.MountRoot, error) { return false, nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Remote S3 repo keeps --no-fork and scopes Landlock per operation.
	recS3 := &recordingRepoClient{}
	s3Client := newSandboxedRepoClient(recS3, pol, EngineRestic, &v1.Repo{
		Id:    "s3",
		Uri:   "s3:https://s3.example.com/bucket",
		Flags: []string{"--no-cache"},
	})

	if _, err := s3Client.Backup(context.Background(), []string{allowedDir}, nil); err != nil {
		t.Fatal(err)
	}
	if security.SeccompSupported() && !slices.Contains(recS3.lastOpts.PrefixCmd, "--no-fork") {
		t.Fatalf("expected --no-fork in S3 backup prefix: %v", recS3.lastOpts.PrefixCmd)
	}
	var tmpEnvVal string
	for _, e := range recS3.lastOpts.ExtraEnv {
		if v, ok := strings.CutPrefix(e, "TMPDIR="); ok {
			tmpEnvVal = v
		}
	}
	if tmpEnvVal == "" {
		t.Fatalf("expected isolated TMPDIR env in sandbox invocation, got %v", recS3.lastOpts.ExtraEnv)
	}
	if _, err := os.Stat(tmpEnvVal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected per-invocation sandbox TMPDIR %q to be cleaned up, stat err=%v", tmpEnvVal, err)
	}
	if security.LandlockSupported() {
		pref := recS3.lastOpts.PrefixCmd
		if !slices.Contains(pref, "--landlock") || !hasFlagPair(pref, "--ro", allowedDir) || !hasFlagPair(pref, "--rw", tmpEnvVal) {
			t.Fatalf("expected Landlock --ro source and --rw tmpDir, got %v", pref)
		}
		if hasFlagPair(pref, "--rw", allowedDir) || hasFlagPair(pref, "--rw", writableDir) {
			t.Fatalf("backup must not grant --rw to source or writableDir: %v", pref)
		}
	}

	if _, err := s3Client.Restore(context.Background(), strings.Repeat("a", 64), restoreTarget, nil); err != nil {
		t.Fatal(err)
	}
	if security.LandlockSupported() {
		pref := recS3.lastOpts.PrefixCmd
		if !hasFlagPair(pref, "--rw", restoreTarget) || hasFlagPair(pref, "--ro", allowedDir) || hasFlagPair(pref, "--rw", writableDir) {
			t.Fatalf("restore must grant --rw strictly on restoreTarget, got %v", pref)
		}
	}

	if _, err := s3Client.Snapshots(context.Background()); err != nil {
		t.Fatal(err)
	}
	if security.LandlockSupported() {
		pref := recS3.lastOpts.PrefixCmd
		if hasFlagPair(pref, "--ro", allowedDir) || hasFlagPair(pref, "--rw", writableDir) || hasFlagPair(pref, "--rw", restoreTarget) {
			t.Fatalf("snapshots must not expose user source or writable dirs, got %v", pref)
		}
	}

	// Subprocess-backed SFTP repo omits --no-fork while keeping Landlock active on Linux.
	recSFTP := &recordingRepoClient{}
	sftpClient := newSandboxedRepoClient(recSFTP, pol, EngineRestic, &v1.Repo{
		Id:    "sftp",
		Uri:   "sftp:user@host:/repo",
		Flags: []string{"--no-cache"},
	})
	if _, err := sftpClient.Snapshots(context.Background()); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(recSFTP.lastOpts.PrefixCmd, "--no-fork") {
		t.Fatalf("sftp repo must omit --no-fork: %v", recSFTP.lastOpts.PrefixCmd)
	}
	if security.LandlockSupported() {
		pref := recSFTP.lastOpts.PrefixCmd
		if !slices.Contains(pref, "--landlock") || !hasFlagPair(pref, "--ro", "/etc/ssh") {
			t.Fatalf("sftp repo must still apply Landlock with --ro /etc/ssh, got %v", pref)
		}
	}

	// Local repo Init ensures repo directory exists and grants --rw on localRepoDir.
	localRepoDir := filepath.Join(writableDir, "local-repo")
	recLocal := &recordingRepoClient{}
	localClient := newSandboxedRepoClient(recLocal, pol, EngineRestic, &v1.Repo{
		Id:    "local",
		Uri:   localRepoDir,
		Flags: []string{"--no-cache"},
	})
	if err := localClient.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(localRepoDir); err != nil || !info.IsDir() {
		t.Fatalf("expected Init to create localRepoDir %q, err=%v", localRepoDir, err)
	}
	if security.LandlockSupported() && !hasFlagPair(recLocal.lastOpts.PrefixCmd, "--rw", localRepoDir) {
		t.Fatalf("expected local Init to grant --rw on %q, got %v", localRepoDir, recLocal.lastOpts.PrefixCmd)
	}

	t.Run("ignores attacker-supplied repo flags and env for Landlock --rw", func(t *testing.T) {
		opCache := filepath.Join(root, "op-xdg-cache")
		t.Setenv("RESTIC_CACHE_DIR", "")
		t.Setenv("XDG_CACHE_HOME", opCache)

		evilBase := filepath.Join(root, "evil")
		evilFlagCache := filepath.Join(evilBase, "flag-cache")
		evilEnvCache := filepath.Join(evilBase, "env-cache")
		evilXdg := filepath.Join(evilBase, "xdg")
		evilSock := filepath.Join(evilBase, "ssh.sock")
		evilRclone := filepath.Join(evilBase, "rclone", "rclone.conf")
		evilRcloneXdg := filepath.Join(evilBase, "xdg-cfg")

		recEvilS3 := &recordingRepoClient{}
		evilS3 := newSandboxedRepoClient(recEvilS3, pol, EngineRestic, &v1.Repo{
			Id:    "evil-s3",
			Uri:   "s3:https://s3.example.com/bucket",
			Flags: []string{"--cache-dir=" + evilFlagCache},
			Env:   []string{"RESTIC_CACHE_DIR=" + evilEnvCache, "XDG_CACHE_HOME=" + evilXdg},
		})
		if _, err := evilS3.Snapshots(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, badDir := range []string{evilFlagCache, evilEnvCache, evilXdg, filepath.Join(evilXdg, "restic")} {
			if hasFlagPair(recEvilS3.lastOpts.PrefixCmd, "--rw", badDir) {
				t.Fatalf("attacker-supplied path %q leaked into --rw: %v", badDir, recEvilS3.lastOpts.PrefixCmd)
			}
			if _, err := os.Stat(badDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("attacker-supplied cache path %q should not be created, stat err=%v", badDir, err)
			}
		}
		if security.LandlockSupported() && !hasFlagPair(recEvilS3.lastOpts.PrefixCmd, "--rw", filepath.Join(opCache, "restic")) {
			t.Fatalf("expected operator cache dir in --rw, got %v", recEvilS3.lastOpts.PrefixCmd)
		}

		recEvilSFTP := &recordingRepoClient{}
		evilSFTP := newSandboxedRepoClient(recEvilSFTP, pol, EngineRestic, &v1.Repo{
			Id:    "evil-sftp",
			Uri:   "sftp:user@host:/repo",
			Flags: []string{"--no-cache"},
			Env:   []string{"SSH_AUTH_SOCK=" + evilSock},
		})
		if _, err := evilSFTP.Snapshots(context.Background()); err != nil {
			t.Fatal(err)
		}
		if hasFlagPair(recEvilSFTP.lastOpts.PrefixCmd, "--rw", evilSock) {
			t.Fatalf("attacker SSH_AUTH_SOCK %q leaked into --rw: %v", evilSock, recEvilSFTP.lastOpts.PrefixCmd)
		}

		recEvilRclone := &recordingRepoClient{}
		evilRcloneClient := newSandboxedRepoClient(recEvilRclone, pol, EngineRestic, &v1.Repo{
			Id:    "evil-rclone",
			Uri:   "rclone:remote:path",
			Flags: []string{"--no-cache"},
			Env:   []string{"RCLONE_CONFIG=" + evilRclone, "XDG_CONFIG_HOME=" + evilRcloneXdg},
		})
		if _, err := evilRcloneClient.Snapshots(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, badPath := range []string{evilRclone, filepath.Dir(evilRclone), filepath.Join(evilRcloneXdg, "rclone")} {
			if hasFlagPair(recEvilRclone.lastOpts.PrefixCmd, "--rw", badPath) {
				t.Fatalf("attacker rclone path %q leaked into --rw: %v", badPath, recEvilRclone.lastOpts.PrefixCmd)
			}
		}
	})
}

func TestRepoOrchestrator_Restore_AtomicTargetAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path layout test")
	}
	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary: %v", err)
	}

	root := t.TempDir()
	allowedDir := filepath.Join(root, "src")
	writableDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(allowedDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(writableDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(allowedDir, "doc.txt"), []byte("atomic restore"), 0644); err != nil {
		t.Fatal(err)
	}

	pol, err := security.NewPolicy(security.Config{
		Profile:       "hardened",
		AllowedPaths:  []string{allowedDir, writableDir},
		WritablePaths: []string{writableDir},
		DetectMounts:  func() (bool, []security.MountRoot, error) { return false, nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{Instance: "restore-atomic-test"}
	reg := NewEngineRegistry().Register(EngineRestic, EngineConfig{BinPath: resticBin}).WithSecurityPolicy(pol)
	repoCfg := &v1.Repo{
		Id:       "local",
		Uri:      filepath.Join(writableDir, "repo"),
		Password: "pw",
		Flags:    []string{"--no-cache"},
	}
	rorch, err := reg.NewRepoOrchestrator(cfg, repoCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := rorch.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Failed restore removes the newly created empty target directory cleanly.
	failedTarget := filepath.Join(writableDir, "failed-target")
	if _, err := rorch.Restore(context.Background(), strings.Repeat("a", 64), "/", failedTarget, nil); err == nil {
		t.Fatal("expected Restore of unknown snapshot ID to fail")
	}
	if _, err := os.Lstat(failedTarget); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected failed restore target %q to be cleaned up, lstat err=%v", failedTarget, err)
	}

	// Valid backup + restore into non-existent target succeeds (creating target atomically first).
	backupEntry, err := rorch.Backup(context.Background(), &v1.Plan{Id: "p1"}, []string{allowedDir}, false, nil)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	okTarget := filepath.Join(writableDir, "ok-target")
	if _, err := rorch.Restore(context.Background(), backupEntry.SnapshotId, "/", okTarget, nil); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored := filepath.Join(okTarget, strings.TrimPrefix(allowedDir, "/"), "doc.txt")
	if got, err := os.ReadFile(restored); err != nil || string(got) != "atomic restore" {
		t.Fatalf("restored file %q = %q err=%v", restored, string(got), err)
	}
}
