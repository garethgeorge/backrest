package orchestrator

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
)

type fakeRepoProber struct {
	guid     string
	onExists func()
}

func (f *fakeRepoProber) Exists(_ context.Context) error {
	if f.onExists != nil {
		f.onExists()
	}
	return nil
}

func (f *fakeRepoProber) Init(_ context.Context) error { return nil }

func (f *fakeRepoProber) RepoGUID() (string, error) { return f.guid, nil }

func TestWithoutPendingRepos(t *testing.T) {
	t.Parallel()

	if got := withoutPendingRepos(nil); got != nil {
		t.Fatalf("withoutPendingRepos(nil) = %v, want nil", got)
	}

	activeCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{{Id: "r1", Guid: "g1"}},
		Plans:    []*v1.Plan{{Id: "p1", Repo: "r1"}},
	}
	if got := withoutPendingRepos(activeCfg); got != activeCfg {
		t.Fatal("withoutPendingRepos with no pending repos should return cfg unchanged")
	}

	mixedCfg := &v1.Config{
		Instance: "inst1",
		Repos: []*v1.Repo{
			{Id: "r1", Guid: "g1"},
			{Id: "r2"}, // pending
		},
		Plans: []*v1.Plan{
			{Id: "p1", Repo: "r1"},
			{Id: "p2", Repo: "r2"},
		},
	}
	filtered := withoutPendingRepos(mixedCfg)
	if filtered == mixedCfg {
		t.Fatal("expected filtered copy when pending repos are present")
	}
	if len(mixedCfg.Repos) != 2 || len(mixedCfg.Plans) != 2 {
		t.Fatalf("original config mutated: repos=%d plans=%d", len(mixedCfg.Repos), len(mixedCfg.Plans))
	}
	if len(filtered.Repos) != 1 || filtered.Repos[0].Id != "r1" {
		t.Fatalf("filtered repos = %+v, want [r1]", filtered.Repos)
	}
	if len(filtered.Plans) != 1 || filtered.Plans[0].Id != "p1" {
		t.Fatalf("filtered plans = %+v, want [p1]", filtered.Plans)
	}
}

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
	rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, _ *v1.Repo) (repoProber, error) {
		calls.Add(1)
		return &fakeRepoProber{}, nil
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

func TestRepoReconcilerSkipsStaleGUIDOnMidProbeURIChange(t *testing.T) {
	t.Parallel()

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: "inst1",
				Repos: []*v1.Repo{
					{Id: "moving", Uri: "/tmp/old-uri"},
				},
			},
		},
	}

	prober := &fakeRepoProber{
		guid: strings.Repeat("c", 64),
		onExists: func() {
			_ = cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
				c.Repos[0].Uri = "/tmp/new-uri"
				return c, nil
			})
		},
	}
	rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, _ *v1.Repo) (repoProber, error) {
		return prober, nil
	}, nil)

	_, newlyActive, err := rec.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if len(newlyActive) != 0 {
		t.Fatalf("expected 0 newlyActive when URI changed mid-probe, got %+v", newlyActive)
	}
	gotCfg, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if !isPendingRepo(gotCfg.Repos[0]) {
		t.Fatalf("expected repo to remain pending after URI change, got %+v", gotCfg.Repos[0])
	}
}
