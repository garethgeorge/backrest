package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

const (
	defaultAutoInitTimeout         = 60 * time.Second
	defaultReconcileInitialBackoff = 15 * time.Second
	defaultReconcileMaxBackoff     = 15 * time.Minute
)

type ensureRepoInitializedFn func(ctx context.Context, r *v1.Repo, allowInit bool) (string, error)

// repoReconciler discovers GUIDs for existing pending repos, initializes pending
// AutoInitialize repos, and retries unreachable repos in the background.
type repoReconciler struct {
	mu               sync.Mutex
	configMgr        *config.ConfigManager
	ensureInit       ensureRepoInitializedFn
	onReposActivated func([]*v1.Repo)
	initialBackoff   time.Duration
	maxBackoff       time.Duration
	trigger          chan struct{}
}

func newRepoReconciler(
	cfgMgr *config.ConfigManager,
	ensureInit ensureRepoInitializedFn,
	onReposActivated func([]*v1.Repo),
) *repoReconciler {
	return &repoReconciler{
		configMgr:        cfgMgr,
		ensureInit:       ensureInit,
		onReposActivated: onReposActivated,
		initialBackoff:   defaultReconcileInitialBackoff,
		maxBackoff:       defaultReconcileMaxBackoff,
		trigger:          make(chan struct{}, 1),
	}
}

func (r *repoReconciler) Trigger() {
	if r == nil || r.trigger == nil {
		return
	}
	select {
	case r.trigger <- struct{}{}:
	default:
	}
}

func (r *repoReconciler) Reconcile(ctx context.Context) (hasPending bool, newlyActive []*v1.Repo, fullErr error) {
	if r == nil || r.configMgr == nil {
		return false, nil, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	cfg, err := r.configMgr.Get()
	if err != nil {
		return true, nil, fmt.Errorf("get config: %w", err)
	}

	// Perform network/subprocess I/O outside the config lock, collecting results.
	type resolvedRepo struct {
		repoID string
		uri    string
		guid   string
	}
	var resolved []resolvedRepo

	for _, rp := range cfg.Repos {
		if !isPendingRepo(rp) {
			continue
		}

		attemptCtx, cancel := context.WithTimeout(ctx, defaultAutoInitTimeout)
		guid, err := r.ensureInit(attemptCtx, rp, rp.AutoInitialize)
		cancel()
		if err != nil {
			if errors.Is(err, restic.ErrRepoNotFound) && !rp.AutoInitialize {
				zap.L().Warn("repository not found at URI and autoInitialize is false; keeping pending", zap.String("repo", rp.Id), zap.String("uri", rp.Uri))
			} else {
				fullErr = multierr.Append(fullErr, fmt.Errorf("reconcile pending repo %q: %w", rp.Id, err))
			}
			hasPending = true
			continue
		}

		zap.L().Info("reconciled repo guid", zap.String("repo", rp.Id))
		resolved = append(resolved, resolvedRepo{repoID: rp.Id, uri: rp.Uri, guid: guid})
	}

	if len(resolved) > 0 {
		var committed []*v1.Repo
		if err := r.configMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			changed := false
			for _, res := range resolved {
				for _, rp := range c.Repos {
					if rp.Id == res.repoID && isPendingRepo(rp) && rp.Uri == res.uri {
						rp.Guid = res.guid
						committed = append(committed, proto.Clone(rp).(*v1.Repo))
						changed = true
						break
					}
				}
			}
			if !changed {
				return nil, nil
			}
			c.Modno++
			return c, nil
		}); err != nil {
			fullErr = multierr.Append(fullErr, fmt.Errorf("update config: %w", err))
			hasPending = true
		} else {
			newlyActive = append(newlyActive, committed...)
		}
	}

	return hasPending, newlyActive, fullErr
}

func (r *repoReconciler) pendingSnapshot() string {
	if r == nil || r.configMgr == nil {
		return ""
	}
	cfg, err := r.configMgr.Get()
	if err != nil {
		return ""
	}
	var parts []string
	for _, rp := range cfg.Repos {
		if isPendingRepo(rp) {
			parts = append(parts, fmt.Sprintf("guid:%s=%s:%v", rp.Id, rp.Uri, rp.AutoInitialize))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Sort(parts)
	return fmt.Sprint(parts)
}

func (r *repoReconciler) Watch(ctx context.Context) {
	if r == nil || r.configMgr == nil {
		return
	}
	initial := r.initialBackoff
	if initial <= 0 {
		initial = defaultReconcileInitialBackoff
	}
	maxBackoff := r.maxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultReconcileMaxBackoff
	}
	backoff := initial

	for ctx.Err() == nil {
		var hasPending bool
		if r.pendingSnapshot() != "" {
			var newlyActive []*v1.Repo
			var err error
			hasPending, newlyActive, err = r.Reconcile(ctx)
			if err != nil {
				zap.L().Warn("background repo reconciliation incomplete, will retry", zap.Error(err), zap.Duration("retry_in", backoff))
			}
			if len(newlyActive) > 0 && r.onReposActivated != nil {
				r.onReposActivated(newlyActive)
			}
		}

		if !hasPending {
			backoff = initial
			select {
			case <-ctx.Done():
				return
			case <-r.trigger:
			}
			continue
		}

		if r.waitBackoff(ctx, backoff, r.pendingSnapshot()) {
			backoff = initial
		} else {
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

// waitBackoff waits until delay elapses, ctx is cancelled, or a trigger arrives
// indicating the pending repo set changed. Returns true when interrupted by a
// pending-set change so the caller resets backoff.
func (r *repoReconciler) waitBackoff(ctx context.Context, delay time.Duration, lastSnap string) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-r.trigger:
			curSnap := r.pendingSnapshot()
			if curSnap == "" || curSnap != lastSnap {
				return true
			}
		}
	}
}

// isPendingRepo reports whether r is still waiting for GUID discovery or
// auto-initialization.
func isPendingRepo(r *v1.Repo) bool {
	return r != nil && r.GetGuid() == ""
}

// withoutPendingRepos returns a copy of cfg without repos still waiting for
// GUID discovery or auto-initialization, and the plans that use them.
func withoutPendingRepos(cfg *v1.Config) *v1.Config {
	if cfg == nil {
		return nil
	}
	pending := map[string]bool{}
	for _, r := range cfg.Repos {
		if isPendingRepo(r) {
			pending[r.Id] = true
		}
	}
	if len(pending) == 0 {
		return cfg
	}
	cfg = proto.Clone(cfg).(*v1.Config)
	cfg.Repos = slices.DeleteFunc(cfg.Repos, func(r *v1.Repo) bool { return pending[r.Id] })
	cfg.Plans = slices.DeleteFunc(cfg.Plans, func(p *v1.Plan) bool {
		if pending[p.Repo] {
			zap.L().Warn("skipping plan until its repo is initialized", zap.String("plan", p.Id), zap.String("repo", p.Repo))
			return true
		}
		return false
	})
	return cfg
}
