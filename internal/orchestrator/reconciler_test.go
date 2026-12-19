package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/pkg/restic"
)

type fakeRepoProber struct {
	existsErr error
	initErr   error
	guid      string
	guidErr   error
	initCalls atomic.Int32
	onExists  func()
}

func (f *fakeRepoProber) Exists(_ context.Context) error {
	if f.onExists != nil {
		f.onExists()
	}
	return f.existsErr
}

func (f *fakeRepoProber) Init(_ context.Context) error {
	f.initCalls.Add(1)
	return f.initErr
}

func (f *fakeRepoProber) RepoGUID() (string, error) {
	return f.guid, f.guidErr
}

func TestIsPendingRepo(t *testing.T) {
	t.Parallel()

	if isPendingRepo(nil) {
		t.Fatal("isPendingRepo(nil) = true, want false")
	}
	if !isPendingRepo(&v1.Repo{Id: "p"}) {
		t.Fatal("isPendingRepo(empty guid) = false, want true")
	}
	if isPendingRepo(&v1.Repo{Id: "a", Guid: "guid-1"}) {
		t.Fatal("isPendingRepo(non-empty guid) = true, want false")
	}
}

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

func TestRepoReconcilerReconcile(t *testing.T) {
	t.Parallel()

	t.Run("discovers existing guid and auto-initializes pending repo", func(t *testing.T) {
		t.Parallel()

		discoveredGUID := strings.Repeat("1", 64)
		autoInitGUID := strings.Repeat("2", 64)
		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "inst1",
					Repos: []*v1.Repo{
						{Id: "already-active", Uri: "/tmp/0", Guid: strings.Repeat("0", 64)},
						{Id: "existing", Uri: "/tmp/1", AutoInitialize: false},
						{Id: "auto-init", Uri: "/tmp/2", AutoInitialize: true},
					},
				},
			},
		}

		probers := map[string]*fakeRepoProber{
			"existing":  {existsErr: nil, guid: discoveredGUID},
			"auto-init": {existsErr: restic.ErrRepoNotFound, guid: autoInitGUID},
		}
		rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, rp *v1.Repo) (repoProber, error) {
			p, ok := probers[rp.Id]
			if !ok {
				t.Fatalf("unexpected probe for repo %q", rp.Id)
			}
			return p, nil
		}, nil)

		hasPending, newlyActive, err := rec.Reconcile(context.Background())
		if err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
		if hasPending {
			t.Fatal("Reconcile() hasPending = true, want false")
		}
		if len(newlyActive) != 2 {
			t.Fatalf("newlyActive = %d, want 2", len(newlyActive))
		}
		if probers["existing"].initCalls.Load() != 0 {
			t.Fatalf("existing repo Init calls = %d, want 0", probers["existing"].initCalls.Load())
		}
		if probers["auto-init"].initCalls.Load() != 1 {
			t.Fatalf("auto-init repo Init calls = %d, want 1", probers["auto-init"].initCalls.Load())
		}

		gotCfg, err := cfgMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		if r := config.FindRepo(gotCfg, "existing"); r == nil || r.Guid != discoveredGUID {
			t.Fatalf("existing repo = %+v, want guid %q", r, discoveredGUID)
		}
		if r := config.FindRepo(gotCfg, "auto-init"); r == nil || r.Guid != autoInitGUID || !r.AutoInitialize {
			t.Fatalf("auto-init repo = %+v, want guid %q with AutoInitialize=true", r, autoInitGUID)
		}
	})

	t.Run("partial errors commit resolved repos and keep failed repos pending", func(t *testing.T) {
		t.Parallel()

		okGUID := strings.Repeat("a", 64)
		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "inst1",
					Repos: []*v1.Repo{
						{Id: "ok-discover", Uri: "/tmp/ok"},
						{Id: "no-auto-init", Uri: "/tmp/noinit", AutoInitialize: false},
						{Id: "bad-config", Uri: "/tmp/badcfg", AutoInitialize: true},
						{Id: "probe-err", Uri: "/tmp/probeerr", AutoInitialize: true},
						{Id: "init-err", Uri: "/tmp/initerr", AutoInitialize: true},
					},
				},
			},
		}

		noAutoInitProber := &fakeRepoProber{existsErr: restic.ErrRepoNotFound}
		rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, rp *v1.Repo) (repoProber, error) {
			switch rp.Id {
			case "ok-discover":
				return &fakeRepoProber{guid: okGUID}, nil
			case "no-auto-init":
				return noAutoInitProber, nil
			case "bad-config":
				return nil, errors.New("missing password")
			case "probe-err":
				return &fakeRepoProber{existsErr: errors.New("network unreachable")}, nil
			case "init-err":
				return &fakeRepoProber{existsErr: restic.ErrRepoNotFound, initErr: errors.New("permission denied")}, nil
			default:
				t.Fatalf("unexpected repo %q", rp.Id)
				return nil, nil
			}
		}, nil)

		hasPending, newlyActive, err := rec.Reconcile(context.Background())
		if err == nil {
			t.Fatal("expected partial error from Reconcile")
		}
		for _, wantSubstr := range []string{"bad-config", "probe-err", "init-err"} {
			if !strings.Contains(err.Error(), wantSubstr) {
				t.Fatalf("error %q missing expected repo %q", err.Error(), wantSubstr)
			}
		}
		if !hasPending {
			t.Fatal("expected hasPending=true with unresolved repos")
		}
		if len(newlyActive) != 1 || newlyActive[0].Id != "ok-discover" || newlyActive[0].Guid != okGUID {
			t.Fatalf("newlyActive = %+v, want [ok-discover]", newlyActive)
		}
		if noAutoInitProber.initCalls.Load() != 0 {
			t.Fatal("repo with AutoInitialize=false must not be initialized")
		}

		gotCfg, err := cfgMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		if r := config.FindRepo(gotCfg, "ok-discover"); r == nil || r.Guid != okGUID {
			t.Fatalf("ok-discover not persisted: %+v", r)
		}
		for _, pendingID := range []string{"no-auto-init", "bad-config", "probe-err", "init-err"} {
			if r := config.FindRepo(gotCfg, pendingID); r == nil || !isPendingRepo(r) {
				t.Fatalf("expected %q to stay pending, got %+v", pendingID, r)
			}
		}
	})

	t.Run("skips stale guid commit if repo uri changed during probe", func(t *testing.T) {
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
	})
}
