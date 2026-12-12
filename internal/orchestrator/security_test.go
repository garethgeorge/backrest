package orchestrator

import (
	"context"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/security"
)

type stubBackupPathResolver struct {
	paths    []string
	warnings []string
	err      error
}

func (s *stubBackupPathResolver) ResolveBackupPaths(_ context.Context, _ *v1.Plan) ([]string, []string, error) {
	return s.paths, s.warnings, s.err
}

func TestTaskRunner_ResolveBackupPaths_SecurityPolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix path layout test")
	}

	root := t.TempDir()
	allowedDir := filepath.Join(root, "allowed")
	deniedDir := filepath.Join(root, "denied")

	pol, err := security.NewPolicy(security.Config{
		Profile:      "hardened",
		AllowedPaths: []string{allowedDir},
		DetectMounts: func() (bool, []security.MountRoot, error) { return false, nil, nil },
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: "sec-test",
			},
		},
	}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := logstore.NewLogStore(filepath.Join(root, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	t.Run("static plan paths checked against policy", func(t *testing.T) {
		orch, err := NewOrchestratorWithEngines(nil, cfgMgr, opLog, ls, WithSecurityPolicy(pol))
		if err != nil {
			t.Fatal(err)
		}
		runner := newTaskRunnerImpl(orch, nil, nil)

		paths, _, err := runner.ResolveBackupPaths(context.Background(), &v1.Plan{
			Id:    "ok-plan",
			Paths: []string{filepath.Join(allowedDir, "sub")},
		})
		if err != nil {
			t.Fatalf("expected allowed path to pass, got %v", err)
		}
		if !reflect.DeepEqual(paths, []string{filepath.Join(allowedDir, "sub")}) {
			t.Fatalf("unexpected paths: %v", paths)
		}

		if _, _, err := runner.ResolveBackupPaths(context.Background(), &v1.Plan{
			Id:    "bad-plan",
			Paths: []string{allowedDir, deniedDir},
		}); err == nil || !strings.Contains(err.Error(), "outside allowed paths") {
			t.Fatalf("expected outside allowed paths error, got %v", err)
		}
	})

	t.Run("dynamically resolved docker paths checked against policy", func(t *testing.T) {
		orch, err := NewOrchestratorWithEngines(
			nil,
			cfgMgr,
			opLog,
			ls,
			WithBackupPathResolver(&stubBackupPathResolver{
				paths: []string{deniedDir},
			}),
			WithSecurityPolicy(pol),
		)
		if err != nil {
			t.Fatal(err)
		}
		runner := newTaskRunnerImpl(orch, nil, nil)

		if _, _, err := runner.ResolveBackupPaths(context.Background(), &v1.Plan{Id: "docker-plan"}); err == nil {
			t.Fatal("expected resolved path outside AllowedPaths to be rejected")
		}
	})
}
