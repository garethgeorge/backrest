package repo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/security"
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
