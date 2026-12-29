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
		ensureInit      func(cfgMgr *config.ConfigManager) ensureRepoInitializedFn
		wantErrSubstr   string
		wantHasPending  bool
		wantNewlyActive int
	}{
		{
			name: "skips stale guid commit if repo uri changed during probe",
			repo: &v1.Repo{Id: "moving", Uri: "/tmp/old-uri"},
			ensureInit: func(cfgMgr *config.ConfigManager) ensureRepoInitializedFn {
				return func(_ context.Context, _ *v1.Repo, _ bool) (string, error) {
					_ = cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
						c.Repos[0].Uri = "/tmp/new-uri"
						return c, nil
					})
					return strings.Repeat("c", 64), nil
				}
			},
			wantHasPending:  false,
			wantNewlyActive: 0,
		},
		{
			name: "ensureInit failure keeps repo pending",
			repo: &v1.Repo{Id: "r1", Uri: "/tmp/r1", AutoInitialize: true},
			ensureInit: func(*config.ConfigManager) ensureRepoInitializedFn {
				return func(_ context.Context, _ *v1.Repo, _ bool) (string, error) {
					return "", errors.New("disk full")
				}
			},
			wantErrSubstr:   "disk full",
			wantHasPending:  true,
			wantNewlyActive: 0,
		},
		{
			name: "ErrRepoNotFound with autoInitialize false keeps repo pending without error",
			repo: &v1.Repo{Id: "r1", Uri: "/tmp/r1", AutoInitialize: false},
			ensureInit: func(*config.ConfigManager) ensureRepoInitializedFn {
				return func(_ context.Context, _ *v1.Repo, allowInit bool) (string, error) {
					if allowInit {
						return "", errors.New("unexpected allowInit=true")
					}
					return "", restic.ErrRepoNotFound
				}
			},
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
			rec := newRepoReconciler(cfgMgr, tc.ensureInit(cfgMgr), nil)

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
		rec := newRepoReconciler(cfgMgr, func(_ context.Context, _ *v1.Repo, _ bool) (string, error) {
			calls.Add(1)
			return "", nil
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
		rec := newRepoReconciler(cfgMgr, func(_ context.Context, _ *v1.Repo, _ bool) (string, error) {
			n := probeCount.Add(1)
			if n == 1 {
				defer close(firstDone)
				return "", errors.New("unreachable")
			}
			return strings.Repeat("d", 64), nil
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

	t.Run("waitBackoff timer expiry and pending-set removal", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name            string
			delay           time.Duration
			mutateBeforeSig func(*config.ConfigManager)
			cancelCtx       bool
			wantReset       bool
		}{
			{
				name:      "timer expiry returns false so Watch doubles backoff",
				delay:     10 * time.Millisecond,
				wantReset: false,
			},
			{
				name:      "ctx cancel returns false",
				delay:     time.Hour,
				cancelCtx: true,
				wantReset: false,
			},
			{
				name:  "pending repo removed during backoff returns true to reset backoff",
				delay: time.Hour,
				mutateBeforeSig: func(cm *config.ConfigManager) {
					_ = cm.Transform(func(c *v1.Config) (*v1.Config, error) {
						c.Repos = nil
						return c, nil
					})
				},
				wantReset: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cfgMgr := &config.ConfigManager{
					Store: &config.MemoryStore{
						Config: &v1.Config{
							Instance: "inst1",
							Repos: []*v1.Repo{
								{Id: "pending", Uri: "/tmp/a", AutoInitialize: true},
							},
						},
					},
				}
				rec := newRepoReconciler(cfgMgr, nil, nil)
				snap := rec.pendingSnapshot()

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				if tc.cancelCtx {
					cancel()
				}
				if tc.mutateBeforeSig != nil {
					tc.mutateBeforeSig(cfgMgr)
					rec.Trigger()
				}

				if got := rec.waitBackoff(ctx, tc.delay, snap); got != tc.wantReset {
					t.Fatalf("waitBackoff() = %v, want %v", got, tc.wantReset)
				}
			})
		}
	})
}
