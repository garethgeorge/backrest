package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	onExists  func()
}

func (f *fakeRepoProber) Exists(_ context.Context) error {
	if f.onExists != nil {
		f.onExists()
	}
	return f.existsErr
}

func (f *fakeRepoProber) Init(_ context.Context) error { return f.initErr }

func (f *fakeRepoProber) RepoGUID() (string, error) { return f.guid, f.guidErr }

func TestWithoutPendingRepos(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		cfg           *v1.Config
		wantSamePtr   bool
		wantRepoIDs   []string
		wantPlanIDs   []string
	}{
		{
			name:        "nil config",
			cfg:         nil,
			wantSamePtr: true,
		},
		{
			name: "no pending repos returns original pointer",
			cfg: &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{{Id: "r1", Guid: "g1"}},
				Plans:    []*v1.Plan{{Id: "p1", Repo: "r1"}},
			},
			wantSamePtr: true,
			wantRepoIDs: []string{"r1"},
			wantPlanIDs: []string{"p1"},
		},
		{
			name: "filters pending repos and dependent plans without mutating input",
			cfg: &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{{Id: "r1", Guid: "g1"}, {Id: "r2"}},
				Plans:    []*v1.Plan{{Id: "p1", Repo: "r1"}, {Id: "p2", Repo: "r2"}},
			},
			wantSamePtr: false,
			wantRepoIDs: []string{"r1"},
			wantPlanIDs: []string{"p1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			origRepos, origPlans := 0, 0
			if tc.cfg != nil {
				origRepos, origPlans = len(tc.cfg.Repos), len(tc.cfg.Plans)
			}

			got := withoutPendingRepos(tc.cfg)
			if (got == tc.cfg) != tc.wantSamePtr {
				t.Fatalf("same pointer = %v, want %v", got == tc.cfg, tc.wantSamePtr)
			}
			if tc.cfg != nil && (len(tc.cfg.Repos) != origRepos || len(tc.cfg.Plans) != origPlans) {
				t.Fatalf("input mutated: repos=%d plans=%d", len(tc.cfg.Repos), len(tc.cfg.Plans))
			}
			if got == nil {
				return
			}
			if len(got.Repos) != len(tc.wantRepoIDs) || len(got.Plans) != len(tc.wantPlanIDs) {
				t.Fatalf("got repos=%+v plans=%+v, want repos=%v plans=%v", got.Repos, got.Plans, tc.wantRepoIDs, tc.wantPlanIDs)
			}
			for i, id := range tc.wantRepoIDs {
				if got.Repos[i].Id != id {
					t.Fatalf("got.Repos[%d].Id = %q, want %q", i, got.Repos[i].Id, id)
				}
			}
			for i, id := range tc.wantPlanIDs {
				if got.Plans[i].Id != id {
					t.Fatalf("got.Plans[%d].Id = %q, want %q", i, got.Plans[i].Id, id)
				}
			}
		})
	}
}

func TestRepoReconcilerPendingSnapshot(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		repos     []*v1.Repo
		wantEmpty bool
	}{
		{
			name:      "no pending repos produces empty snapshot",
			repos:     []*v1.Repo{{Id: "active", Uri: "/tmp/a", Guid: strings.Repeat("a", 64)}},
			wantEmpty: true,
		},
		{
			name: "pending repo produces non-empty snapshot",
			repos: []*v1.Repo{
				{Id: "active", Uri: "/tmp/a", Guid: strings.Repeat("a", 64)},
				{Id: "pending", Uri: "/tmp/p"},
			},
			wantEmpty: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgMgr := &config.ConfigManager{
				Store: &config.MemoryStore{
					Config: &v1.Config{
						Version:  migrations.CurrentVersion,
						Instance: "inst1",
						Repos:    tc.repos,
					},
				},
			}
			rec := newRepoReconciler(cfgMgr, nil, nil)
			snap := rec.pendingSnapshot()
			if (snap == "") != tc.wantEmpty {
				t.Fatalf("pendingSnapshot() = %q, wantEmpty=%v", snap, tc.wantEmpty)
			}
		})
	}
}

func TestRepoReconcilerReconcileEdgeCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name            string
		repo            *v1.Repo
		prober          func(cfgMgr *config.ConfigManager) *fakeRepoProber
		wantErrSubstr   string
		wantHasPending  bool
		wantNewlyActive int
	}{
		{
			name: "skips stale guid commit if repo uri changed during probe",
			repo: &v1.Repo{Id: "moving", Uri: "/tmp/old-uri"},
			prober: func(cfgMgr *config.ConfigManager) *fakeRepoProber {
				return &fakeRepoProber{
					guid: strings.Repeat("c", 64),
					onExists: func() {
						_ = cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
							c.Repos[0].Uri = "/tmp/new-uri"
							return c, nil
						})
					},
				}
			},
			wantHasPending:  false,
			wantNewlyActive: 0,
		},
		{
			name: "RepoGUID failure after Exists keeps repo pending",
			repo: &v1.Repo{Id: "r1", Uri: "/tmp/r1"},
			prober: func(*config.ConfigManager) *fakeRepoProber {
				return &fakeRepoProber{guidErr: errors.New("corrupt config")}
			},
			wantErrSubstr:   "corrupt config",
			wantHasPending:  true,
			wantNewlyActive: 0,
		},
		{
			name: "Init failure on AutoInitialize keeps repo pending",
			repo: &v1.Repo{Id: "r1", Uri: "/tmp/r1", AutoInitialize: true},
			prober: func(*config.ConfigManager) *fakeRepoProber {
				return &fakeRepoProber{existsErr: restic.ErrRepoNotFound, initErr: errors.New("disk full")}
			},
			wantErrSubstr:   "disk full",
			wantHasPending:  true,
			wantNewlyActive: 0,
		},
		{
			name: "RepoGUID failure after Init keeps repo pending",
			repo: &v1.Repo{Id: "r1", Uri: "/tmp/r1", AutoInitialize: true},
			prober: func(*config.ConfigManager) *fakeRepoProber {
				return &fakeRepoProber{existsErr: restic.ErrRepoNotFound, guidErr: errors.New("guid unreadable")}
			},
			wantErrSubstr:   "guid unreadable",
			wantHasPending:  true,
			wantNewlyActive: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgMgr := &config.ConfigManager{
				Store: &config.MemoryStore{
					Config: &v1.Config{
						Version:  migrations.CurrentVersion,
						Instance: "inst1",
						Repos:    []*v1.Repo{tc.repo},
					},
				},
			}
			p := tc.prober(cfgMgr)
			rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, _ *v1.Repo) (repoProber, error) {
				return p, nil
			}, nil)

			hasPending, newlyActive, err := rec.Reconcile(context.Background())
			if tc.wantErrSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("Reconcile() err = %v, want substring %q", err, tc.wantErrSubstr)
				}
			} else if err != nil {
				t.Fatalf("Reconcile() unexpected err = %v", err)
			}
			if hasPending != tc.wantHasPending {
				t.Fatalf("hasPending = %v, want %v", hasPending, tc.wantHasPending)
			}
			if len(newlyActive) != tc.wantNewlyActive {
				t.Fatalf("newlyActive = %d, want %d", len(newlyActive), tc.wantNewlyActive)
			}
			gotCfg, err := cfgMgr.Get()
			if err != nil {
				t.Fatal(err)
			}
			if !isPendingRepo(gotCfg.Repos[0]) {
				t.Fatalf("expected repo to remain pending, got %+v", gotCfg.Repos[0])
			}
		})
	}
}

func TestRepoReconcilerWatch(t *testing.T) {
	t.Parallel()

	t.Run("cancelled context returns without reconciling", func(t *testing.T) {
		t.Parallel()
		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "inst1",
					Repos:    []*v1.Repo{{Id: "pending", Uri: "/tmp/p"}},
				},
			},
		}
		var calls atomic.Int32
		rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, _ *v1.Repo) (repoProber, error) {
			calls.Add(1)
			return &fakeRepoProber{}, nil
		}, nil)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec.Watch(ctx)
		if calls.Load() != 0 {
			t.Fatalf("Watch(cancelled) called probe %d times, want 0", calls.Load())
		}
	})

	t.Run("trigger interrupts backoff when pending snapshot changes and cancels cleanly", func(t *testing.T) {
		t.Parallel()
		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "inst1",
					Repos:    []*v1.Repo{{Id: "pending", Uri: "/tmp/old"}},
				},
			},
		}

		firstDone := make(chan struct{})
		activated := make(chan []*v1.Repo, 1)
		var probeCount atomic.Int32
		rec := newRepoReconciler(cfgMgr, func(_ *v1.Config, rp *v1.Repo) (repoProber, error) {
			n := probeCount.Add(1)
			if n == 1 {
				defer close(firstDone)
				return &fakeRepoProber{existsErr: errors.New("unreachable")}, nil
			}
			return &fakeRepoProber{guid: strings.Repeat("d", 64)}, nil
		}, func(repos []*v1.Repo) {
			activated <- repos
		})
		rec.initialBackoff = time.Hour
		rec.maxBackoff = time.Hour

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			rec.Watch(ctx)
		}()

		select {
		case <-firstDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for initial probe")
		}

		// Send an unchanged-snapshot trigger and wait for Watch to consume it inside
		// its backoff select loop (proving lastSnap was recorded with "/tmp/old"
		// and proving an unchanged trigger does not wake the 1h timer).
		rec.Trigger()
		deadline := time.Now().Add(2 * time.Second)
		for len(rec.trigger) > 0 {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for Watch to enter backoff select")
			}
			time.Sleep(time.Millisecond)
		}

		// Mutating the pending repo URI changes pendingSnapshot and interrupts backoff.
		if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			c.Repos[0].Uri = "/tmp/fixed"
			return c, nil
		}); err != nil {
			t.Fatal(err)
		}
		// Trigger twice back-to-back to also exercise the full-buffer drop branch.
		rec.Trigger()
		rec.Trigger()

		select {
		case repos := <-activated:
			if len(repos) != 1 || repos[0].Id != "pending" {
				t.Fatalf("unexpected activated repos: %+v", repos)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for trigger-woken reconciliation")
		}

		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Watch did not exit after cancel")
		}
	})
}
