package repo

import (
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/env"
	lru "github.com/hashicorp/golang-lru/v2"
)

// minCacheableIDLen is restic's short snapshot ID length.
const minCacheableIDLen = 8

// snapshotCache memoizes read-only snapshot queries (directory listings and
// diffs). Snapshots are immutable, so the result for a given snapshot ID never
// changes and can be served without spawning another restic process, which is
// slow on remote repos (every invocation reopens the repo and loads the index).
//
// The cache lives in a RepoOrchestrator, which is rebuilt when the repo config
// changes, so a changed URI or credentials never serves stale entries. The
// zero value is ready to use. Sizes come from BACKREST_SNAPSHOT_CACHE_LISTINGS
// and BACKREST_SNAPSHOT_CACHE_DIFFS (see the env package); a size of 0 disables
// that cache.
type snapshotCache struct {
	once     sync.Once
	listings *lru.Cache[string, []*v1.LsEntry]
	diffs    *lru.Cache[string, []*v1.DiffEntry]
}

func (c *snapshotCache) init() {
	c.once.Do(func() {
		// lru.New fails only for a non-positive size, which leaves the
		// corresponding cache nil, i.e. disabled.
		if n := env.SnapshotCacheListings(); n > 0 {
			c.listings, _ = lru.New[string, []*v1.LsEntry](n)
		}
		if n := env.SnapshotCacheDiffs(); n > 0 {
			c.diffs, _ = lru.New[string, []*v1.DiffEntry](n)
		}
	})
}

// isCacheableSnapshotID reports whether results for id are immutable. Only
// concrete (hex) snapshot IDs qualify; aliases such as "latest" resolve to a
// different snapshot over time and must never be cached. Very short prefixes
// are excluded too, as they can become ambiguous when new snapshots appear.
func isCacheableSnapshotID(id string) bool {
	return len(id) >= minCacheableIDLen && snapshotIDPattern.MatchString(id)
}

func listingKey(snapshotID, path string) string { return snapshotID + "\x00" + path }

func diffKey(from, to string) string { return from + "\x00" + to }

func (c *snapshotCache) getListing(snapshotID, path string) ([]*v1.LsEntry, bool) {
	if !isCacheableSnapshotID(snapshotID) {
		return nil, false
	}
	c.init()
	if c.listings == nil {
		return nil, false
	}
	return c.listings.Get(listingKey(snapshotID, path))
}

func (c *snapshotCache) putListing(snapshotID, path string, entries []*v1.LsEntry) {
	if !isCacheableSnapshotID(snapshotID) {
		return
	}
	c.init()
	if c.listings == nil {
		return
	}
	c.listings.Add(listingKey(snapshotID, path), entries)
}

func (c *snapshotCache) getDiff(from, to string) ([]*v1.DiffEntry, bool) {
	c.init()
	if c.diffs == nil {
		return nil, false
	}
	return c.diffs.Get(diffKey(from, to))
}

func (c *snapshotCache) putDiff(from, to string, entries []*v1.DiffEntry) {
	c.init()
	if c.diffs == nil {
		return
	}
	c.diffs.Add(diffKey(from, to), entries)
}
