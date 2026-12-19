package orchestrator

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
)

func TestRepoReconcilerPendingSnapshotAndCancelledWatch(t *testing.T) {
	t.Parallel()

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: "inst1",
				Repos: []*v1.Repo{
					{Id: "active", Uri: "/tmp/a", Guid: strings.Repeat("a", 64)},
				},
			},
		},
	}

	var calls atomic.Int32
	rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, _ *v1.Repo) (*repo.RepoOrchestrator, error) {
		calls.Add(1)
		return nil, nil
	}, nil)

	if got := rec.pendingSnapshot(); got != "" {
		t.Fatalf("pendingSnapshot() with no pending repos = %q, want empty string", got)
	}

	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos = append(c.Repos, &v1.Repo{Id: "pending", Uri: "/tmp/p"})
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := rec.pendingSnapshot(); got == "" {
		t.Fatal("pendingSnapshot() with pending repo returned empty string")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec.Watch(ctx)
	if calls.Load() != 0 {
		t.Fatalf("Watch(cancelled ctx) invoked Reconcile %d times, want 0", calls.Load())
	}
}
