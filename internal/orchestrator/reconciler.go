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
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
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

// repoReconciler resolves pending repos: repos in the config that have no GUID
// yet. It discovers the GUID of an existing repo, or initializes the repo if
// it doesn't exist and auto-initialization is enabled, and records the GUID in
// the config. Repos that can't be resolved yet are retried with backoff.
type repoReconciler struct {
	configMgr *config.ConfigManager
	newRepo   func(*v1.Config, *v1.Repo) (*repo.RepoOrchestrator, error)
	// onResolved is called with repos whose GUIDs were recorded by run.
	onResolved     func([]*v1.Repo)
	initialBackoff time.Duration

	mu      sync.Mutex // serializes reconcile.
	trigger chan struct{}
}

func newRepoReconciler(configMgr *config.ConfigManager, newRepo func(*v1.Config, *v1.Repo) (*repo.RepoOrchestrator, error), onResolved func([]*v1.Repo)) *repoReconciler {
	return &repoReconciler{
		configMgr:      configMgr,
		newRepo:        newRepo,
		onResolved:     onResolved,
		initialBackoff: defaultReconcileInitialBackoff,
		trigger:        make(chan struct{}, 1),
	}
}

// poke asks run to look at the pending repos again now, e.g. after a config
// change.
func (rr *repoReconciler) poke() {
	select {
	case rr.trigger <- struct{}{}:
	default:
	}
}

// reconcile tries once to resolve every pending repo. It reports whether any
// remain pending and which repos were resolved.
func (rr *repoReconciler) reconcile(ctx context.Context) (pending bool, resolved []*v1.Repo, err error) {
	rr.mu.Lock()
	defer rr.mu.Unlock()

	cfg, err := rr.configMgr.Get()
	if err != nil {
		return true, nil, fmt.Errorf("get config: %w", err)
	}

	// Probe repos (network/subprocess I/O) before taking the config lock.
	type found struct{ repoID, uri, guid string }
	var founds []found
	for _, r := range cfg.Repos {
		if r.Guid != "" {
			continue
		}
		guid, probeErr := rr.resolve(ctx, cfg, r)
		if probeErr != nil {
			err = multierr.Append(err, probeErr)
		}
		if guid == "" {
			pending = true
			continue
		}
		founds = append(founds, found{r.Id, r.Uri, guid})
	}
	if len(founds) == 0 {
		return pending, nil, err
	}

	if txErr := rr.configMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		changed := false
		for _, f := range founds {
			for _, r := range c.Repos {
				// Skip repos edited since they were probed.
				if r.Id == f.repoID && r.Guid == "" && r.Uri == f.uri {
					r.Guid = f.guid
					resolved = append(resolved, proto.Clone(r).(*v1.Repo))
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
	}); txErr != nil {
		return true, nil, multierr.Append(err, fmt.Errorf("update config: %w", txErr))
	}
	return pending, resolved, err
}

// resolve returns r's GUID, initializing the repo first if it doesn't exist
// and r allows it. It returns "" if r can't be resolved yet.
func (rr *repoReconciler) resolve(ctx context.Context, cfg *v1.Config, r *v1.Repo) (string, error) {
	rorch, err := rr.newRepo(cfg, r)
	if err != nil {
		return "", fmt.Errorf("configure pending repo %q: %w", r.Id, err)
	}

	probeCtx, cancel := context.WithTimeout(ctx, defaultAutoInitTimeout)
	existsErr := rorch.Exists(probeCtx)
	cancel()

	switch {
	case existsErr == nil:
		zap.L().Info("discovered existing repo guid", zap.String("repo", r.Id))
	case errors.Is(existsErr, restic.ErrRepoNotFound) && !r.AutoInitialize:
		zap.L().Warn("repository not found at URI and autoInitialize is false; keeping pending", zap.String("repo", r.Id), zap.String("uri", r.Uri))
		return "", nil
	case errors.Is(existsErr, restic.ErrRepoNotFound):
		zap.L().Info("auto-initializing repo", zap.String("repo", r.Id))
		initCtx, cancel := context.WithTimeout(ctx, defaultAutoInitTimeout)
		initErr := rorch.Init(initCtx)
		cancel()
		if initErr != nil {
			return "", fmt.Errorf("auto-initialize repo %q: %w", r.Id, initErr)
		}
	default:
		return "", fmt.Errorf("probe pending repo %q: %w", r.Id, existsErr)
	}

	guid, err := rorch.RepoGUID()
	if err != nil {
		return "", fmt.Errorf("get repo %q guid: %w", r.Id, err)
	}
	return guid, nil
}

// pendingSnapshot summarizes the pending repos, to notice when they change.
// It is "" when no repos are pending.
func (rr *repoReconciler) pendingSnapshot() string {
	cfg, err := rr.configMgr.Get()
	if err != nil {
		return ""
	}
	var parts []string
	for _, r := range cfg.Repos {
		if r.Guid == "" {
			parts = append(parts, fmt.Sprintf("guid:%s=%s:%v", r.Id, r.Uri, r.AutoInitialize))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Sort(parts)
	return fmt.Sprint(parts)
}

// run resolves pending repos until ctx is done. While repos stay pending it
// retries with exponential backoff, starting over immediately when the
// pending repos change; with none pending it waits for poke.
func (rr *repoReconciler) run(ctx context.Context) {
	initial := rr.initialBackoff
	if initial <= 0 {
		initial = defaultReconcileInitialBackoff
	}
	backoff := initial
	for {
		if rr.pendingSnapshot() == "" {
			backoff = initial
			select {
			case <-ctx.Done():
				return
			case <-rr.trigger:
				continue
			}
		}

		pending, resolved, err := rr.reconcile(ctx)
		if err != nil {
			zap.L().Warn("background repo reconciliation incomplete, will retry", zap.Error(err), zap.Duration("retry_in", backoff))
		}
		if len(resolved) > 0 && rr.onResolved != nil {
			rr.onResolved(resolved)
		}
		if !pending {
			continue
		}

		changed, ok := rr.waitToRetry(ctx, backoff, rr.pendingSnapshot())
		if !ok {
			return
		}
		if changed {
			backoff = initial
		} else {
			backoff = min(backoff*2, defaultReconcileMaxBackoff)
		}
	}
}

// waitToRetry waits for d, or until a poke finds the pending repos differ
// from snap (reporting changed). It returns ok=false if ctx ends.
func (rr *repoReconciler) waitToRetry(ctx context.Context, d time.Duration, snap string) (changed, ok bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, false
		case <-timer.C:
			return false, true
		case <-rr.trigger:
			if rr.pendingSnapshot() != snap {
				return true, true
			}
		}
	}
}
