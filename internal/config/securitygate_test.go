package config

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/security"
)

func TestSecurityPolicyStore_WriteGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path layout test")
	}

	root := t.TempDir()
	allowedDir := filepath.Join(root, "allowed")
	writableDir := filepath.Join(root, "writable")
	outsideDir := filepath.Join(root, "outside")

	pol, err := security.NewPolicy(security.Config{
		Profile:       "hardened",
		AllowedPaths:  []string{allowedDir, writableDir},
		WritablePaths: []string{writableDir},
		DetectMounts:  func() (bool, []security.MountRoot, error) { return false, nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	baseCfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "gate-test",
		Repos: []*v1.Repo{
			{
				Id:       "legacy-repo",
				Guid:     strings.Repeat("a", 64),
				Uri:      filepath.Join(outsideDir, "legacy-repo"),
				Password: "pw",
				Flags:    []string{"--password-command=legacy"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "legacy-plan",
				Repo:  "legacy-repo",
				Paths: []string{filepath.Join(outsideDir, "legacy-data")},
			},
		},
	}

	mgr := &ConfigManager{
		Store: NewSecurityPolicyStore(&MemoryStore{Config: baseCfg}, pol),
	}

	// Unchanged legacy entries allow unrelated updates (e.g. adding remote s3 repo & allowed plan).
	if err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos = append(c.Repos, &v1.Repo{
			Id:       "ok-s3",
			Guid:     strings.Repeat("b", 64),
			Uri:      "s3:https://s3.example.com/bucket",
			Password: "pw",
			Flags:    []string{"--no-cache"},
			Env:      []string{"AWS_ACCESS_KEY_ID=abc"},
		})
		c.Plans = append(c.Plans, &v1.Plan{
			Id:          "ok-plan",
			Repo:        "ok-s3",
			Paths:       []string{allowedDir},
			BackupFlags: []string{"--one-file-system"},
		})
		return c, nil
	}); err != nil {
		t.Fatalf("expected allowed mutation with untouched legacy entries to pass: %v", err)
	}

	rejectCases := []struct {
		name   string
		mutate func(*v1.Config)
	}{
		{
			name: "disallow new plan path outside allowed roots",
			mutate: func(c *v1.Config) {
				c.Plans[1].Paths = append(c.Plans[1].Paths, outsideDir)
			},
		},
		{
			name: "disallow new plan backup flag",
			mutate: func(c *v1.Config) {
				c.Plans[1].BackupFlags = []string{"--files-from=/etc/passwd"}
			},
		},
		{
			name: "disallow new local repo outside writable roots",
			mutate: func(c *v1.Config) {
				c.Repos = append(c.Repos, &v1.Repo{
					Id:       "bad-local",
					Guid:     strings.Repeat("c", 64),
					Uri:      filepath.Join(outsideDir, "repo"),
					Password: "pw",
				})
			},
		},
		{
			name: "disallow sftp repo without subprocess_backends",
			mutate: func(c *v1.Config) {
				c.Repos = append(c.Repos, &v1.Repo{
					Id:       "sftp-repo",
					Guid:     strings.Repeat("d", 64),
					Uri:      "sftp:user@host:/repo",
					Password: "pw",
				})
			},
		},
		{
			name: "disallow opendal:fs repo outside writable roots",
			mutate: func(c *v1.Config) {
				c.Repos = append(c.Repos, &v1.Repo{
					Id:       "opendal-fs-bad",
					Guid:     strings.Repeat("e", 64),
					Uri:      "opendal:fs",
					Password: "pw",
					Env:      []string{"OPENDAL_ROOT=" + outsideDir},
				})
			},
		},
		{
			name: "disallow dangerous repo flag change",
			mutate: func(c *v1.Config) {
				c.Repos[1].Flags = []string{"--password-command=id"}
			},
		},
		{
			name: "disallow dangerous repo env change",
			mutate: func(c *v1.Config) {
				c.Repos[1].Env = []string{"RESTIC_PASSWORD_COMMAND=id"}
			},
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
				tc.mutate(c)
				return c, nil
			})
			if !errors.Is(err, security.ErrPolicyViolation) {
				t.Fatalf("expected ErrPolicyViolation, got %v", err)
			}
		})
	}
}
