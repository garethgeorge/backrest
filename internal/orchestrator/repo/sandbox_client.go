package repo

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/security"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/pkg/rustic"
)

// sandboxedRepoClient wraps a RepoClient so every engine invocation receives a
// fail-closed, least-privilege kernel sandbox prefix (seccomp no-fork + Landlock)
// scoped strictly to the files needed by that operation.
type sandboxedRepoClient struct {
	inner        RepoClient
	policy       *security.Policy
	engine       Engine
	repoConfig   *v1.Repo
	localRepoDir string
	allowFork    bool
}

var _ RepoClient = (*sandboxedRepoClient)(nil)

func newSandboxedRepoClient(inner RepoClient, policy *security.Policy, engine Engine, expandedRepo *v1.Repo) *sandboxedRepoClient {
	return &sandboxedRepoClient{
		inner:        inner,
		policy:       policy,
		engine:       engine,
		repoConfig:   expandedRepo,
		localRepoDir: security.LocalRepoRoot(expandedRepo.GetUri(), expandedRepo.GetEnv()),
		allowFork:    security.IsSubprocessBackendURI(expandedRepo.GetUri()),
	}
}

func (s *sandboxedRepoClient) cacheDirs() []string {
	parsedFlags, _ := parseRepoFlags(s.repoConfig.GetFlags(), s.repoConfig.GetId())
	if slices.Contains(parsedFlags, "--no-cache") {
		return nil
	}

	envKey := "RESTIC_CACHE_DIR"
	if s.engine == EngineRustic {
		envKey = "RUSTIC_CACHE_DIR"
	}

	var dir string
	if d := strings.TrimSpace(os.Getenv(envKey)); d != "" {
		dir = d
	} else if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		dir = filepath.Join(xdg, string(s.engine))
	} else if userCache, err := os.UserCacheDir(); err == nil && userCache != "" {
		dir = filepath.Join(userCache, string(s.engine))
	}
	if dir == "" {
		return nil
	}

	_ = os.MkdirAll(dir, 0700)
	return []string{dir}
}

func (s *sandboxedRepoClient) buildSandboxPaths(extraRO, extraRW []string) (roPaths, rwPaths []string) {
	rwPaths = append(rwPaths, extraRW...)
	if s.localRepoDir != "" {
		rwPaths = append(rwPaths, s.localRepoDir)
	}
	rwPaths = append(rwPaths, s.cacheDirs()...)

	roPaths = append(roPaths, extraRO...)
	if s.engine == EngineRustic {
		if profPath, err := rustic.EmptyProfilePath(); err == nil && profPath != "" {
			roPaths = append(roPaths, profPath)
		}
	}

	lowerURI := strings.ToLower(strings.TrimSpace(s.repoConfig.GetUri()))
	switch {
	case strings.HasPrefix(lowerURI, "sftp:"):
		roPaths = append(roPaths, env.SSHDir(), "/etc/ssh")
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			roPaths = append(roPaths, filepath.Join(home, ".ssh"))
		}
		if sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK")); sock != "" {
			rwPaths = append(rwPaths, sock)
		}
	case strings.HasPrefix(lowerURI, "rclone:"):
		if cfgFile := strings.TrimSpace(os.Getenv("RCLONE_CONFIG")); cfgFile != "" {
			if filepath.Base(filepath.Dir(cfgFile)) == "rclone" {
				rwPaths = append(rwPaths, filepath.Dir(cfgFile))
			} else {
				rwPaths = append(rwPaths, cfgFile)
			}
		} else if xdgCfg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdgCfg != "" {
			rwPaths = append(rwPaths, filepath.Join(xdgCfg, "rclone"))
		} else if userCfg, err := os.UserConfigDir(); err == nil && userCfg != "" {
			rwPaths = append(rwPaths, filepath.Join(userCfg, "rclone"))
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			legacy := filepath.Join(home, ".rclone.conf")
			if _, err := os.Stat(legacy); err == nil {
				rwPaths = append(rwPaths, legacy)
			}
		}
	}

	return roPaths, rwPaths
}

func (s *sandboxedRepoClient) withSandbox(extraRO, extraRW []string, fn func(...Option) error) error {
	if s.policy == nil || (!s.policy.SeccompActive() && !s.policy.LandlockActive()) {
		return fn()
	}

	var sandboxOpts []Option
	rwCopy := slices.Clone(extraRW)
	if tmpDir, err := os.MkdirTemp("", "backrest-sandbox-*"); err == nil {
		defer os.RemoveAll(tmpDir)
		sandboxOpts = append(sandboxOpts, WithEnv("TMPDIR="+tmpDir))
		rwCopy = append(rwCopy, tmpDir)
	} else {
		rwCopy = append(rwCopy, os.TempDir())
	}

	roPaths, rwPaths := s.buildSandboxPaths(extraRO, rwCopy)
	prefix := s.policy.BuildSandboxPrefix(security.SandboxSpec{
		AllowFork: s.allowFork,
		ROPaths:   roPaths,
		RWPaths:   rwPaths,
	})
	if len(prefix) == 0 {
		return fn()
	}
	sandboxOpts = append(sandboxOpts, WithPrefixCommand(prefix...))
	return fn(sandboxOpts...)
}

func combineOpts(callerOpts, sandboxOpts []Option) []Option {
	out := make([]Option, 0, len(callerOpts)+len(sandboxOpts))
	out = append(out, callerOpts...)
	out = append(out, sandboxOpts...)
	return out
}

func (s *sandboxedRepoClient) Exists(ctx context.Context, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.Exists(ctx, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Config(ctx context.Context, opts ...Option) (restic.RepoConfig, error) {
	var cfg restic.RepoConfig
	err := s.withSandbox(nil, nil, func(sOpts ...Option) error {
		var err error
		cfg, err = s.inner.Config(ctx, combineOpts(opts, sOpts)...)
		return err
	})
	return cfg, err
}

func (s *sandboxedRepoClient) Init(ctx context.Context, opts ...Option) error {
	if s.localRepoDir != "" {
		if err := os.MkdirAll(s.localRepoDir, 0700); err != nil {
			return err
		}
	}
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.Init(ctx, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Snapshots(ctx context.Context, opts ...Option) ([]*restic.Snapshot, error) {
	var snaps []*restic.Snapshot
	err := s.withSandbox(nil, nil, func(sOpts ...Option) error {
		var err error
		snaps, err = s.inner.Snapshots(ctx, combineOpts(opts, sOpts)...)
		return err
	})
	return snaps, err
}

func (s *sandboxedRepoClient) Backup(ctx context.Context, paths []string, progressCallback func(*restic.BackupProgressEntry), opts ...Option) (*restic.BackupProgressEntry, error) {
	var summary *restic.BackupProgressEntry
	err := s.withSandbox(paths, nil, func(sOpts ...Option) error {
		var err error
		summary, err = s.inner.Backup(ctx, paths, progressCallback, combineOpts(opts, sOpts)...)
		return err
	})
	return summary, err
}

func (s *sandboxedRepoClient) ListDirectory(ctx context.Context, snapshotID, dirPath string, opts ...Option) ([]*restic.LsEntry, error) {
	var entries []*restic.LsEntry
	err := s.withSandbox(nil, nil, func(sOpts ...Option) error {
		var err error
		entries, err = s.inner.ListDirectory(ctx, snapshotID, dirPath, combineOpts(opts, sOpts)...)
		return err
	})
	return entries, err
}

func (s *sandboxedRepoClient) Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ...Option) (*restic.ForgetResult, error) {
	var res *restic.ForgetResult
	err := s.withSandbox(nil, nil, func(sOpts ...Option) error {
		var err error
		res, err = s.inner.Forget(ctx, policy, combineOpts(opts, sOpts)...)
		return err
	})
	return res, err
}

func (s *sandboxedRepoClient) ForgetSnapshot(ctx context.Context, snapshotID string, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.ForgetSnapshot(ctx, snapshotID, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Prune(ctx context.Context, output io.Writer, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.Prune(ctx, output, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Check(ctx context.Context, output io.Writer, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.Check(ctx, output, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Restore(ctx context.Context, snapshotID, target string, progressCallback func(*restic.RestoreProgressEntry), opts ...Option) (*restic.RestoreProgressEntry, error) {
	var summary *restic.RestoreProgressEntry
	err := s.withSandbox(nil, []string{target}, func(sOpts ...Option) error {
		var err error
		summary, err = s.inner.Restore(ctx, snapshotID, target, progressCallback, combineOpts(opts, sOpts)...)
		return err
	})
	return summary, err
}

func (s *sandboxedRepoClient) Dump(ctx context.Context, snapshotID, filePath string, output io.Writer, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.Dump(ctx, snapshotID, filePath, output, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Stats(ctx context.Context, opts ...Option) (*restic.RepoStats, error) {
	var stats *restic.RepoStats
	err := s.withSandbox(nil, nil, func(sOpts ...Option) error {
		var err error
		stats, err = s.inner.Stats(ctx, combineOpts(opts, sOpts)...)
		return err
	})
	return stats, err
}

func (s *sandboxedRepoClient) AddTags(ctx context.Context, snapshotIDs, tags []string, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.AddTags(ctx, snapshotIDs, tags, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) Unlock(ctx context.Context, opts ...Option) error {
	return s.withSandbox(nil, nil, func(sOpts ...Option) error {
		return s.inner.Unlock(ctx, combineOpts(opts, sOpts)...)
	})
}

func (s *sandboxedRepoClient) GenericCommand(ctx context.Context, args []string, opts ...Option) error {
	return s.withSandbox(s.policy.AllowedPaths(), s.policy.WritablePaths(), func(sOpts ...Option) error {
		return s.inner.GenericCommand(ctx, args, combineOpts(opts, sOpts)...)
	})
}
