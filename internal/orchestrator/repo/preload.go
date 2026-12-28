package repo

import (
	"context"
	"errors"
	"time"

	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
)

// preloadTimeout bounds one background preload.
const preloadTimeout = 15 * time.Minute

// recursiveLister is implemented by repo clients that can list a whole snapshot
// with a single command (restic). Clients without it are never preloaded.
type recursiveLister interface {
	ListRecursive(ctx context.Context, snapshotID string, maxEntries int, opts ...Option) ([]*restic.LsEntry, error)
}

// maybePreloadSnapshot starts, at most once per snapshot, a background load of
// the snapshot's complete folder index so that opening further folders is
// served from memory instead of spawning one restic process per folder. The
// listing is aborted without effect if the snapshot has more entries than
// BACKREST_SNAPSHOT_VIEWER_PRELOAD_MAX_ENTRIES, so huge snapshots keep the on-demand
// behaviour and never cost much memory or time.
func (r *RepoOrchestrator) maybePreloadSnapshot(snapshotID string) {
	maxEntries := env.SnapshotPreloadMaxEntries()
	lister, ok := r.repo.(recursiveLister)
	if maxEntries <= 0 || env.SnapshotCacheListings() <= 0 || !ok || !isCacheableSnapshotID(snapshotID) {
		return
	}
	if !r.cache.markPreloadStarted(snapshotID) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), preloadTimeout)
		defer cancel()
		start := time.Now()
		entries, err := lister.ListRecursive(ctx, snapshotID, maxEntries)
		if err != nil {
			if errors.Is(err, restic.ErrTooManyEntries) {
				zap.S().Debugf("snapshot %v has more than %d entries, not preloading", snapshotID, maxEntries)
			} else {
				zap.S().Debugf("preloading snapshot %v failed: %v", snapshotID, err)
			}
			return
		}
		r.cache.putPreloaded(snapshotID, buildListingIndex(entries))
		zap.S().Debugf("preloaded %d entries of snapshot %v in %v", len(entries), snapshotID, time.Since(start))
	}()
}
