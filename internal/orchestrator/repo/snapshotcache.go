package repo

import (
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	// maxCachedListings bounds the number of cached directory listings per repo.
	maxCachedListings = 512
	// maxCachedDiffs bounds the number of cached snapshot diffs per repo.
	maxCachedDiffs = 32
	// minCacheableIDLen is restic's short snapshot ID length.
	minCacheableIDLen = 8
)

// snapshotCache memoizes read-only snapshot queries (directory listings and
// diffs). Snapshots are immutable, so the result for a given snapshot ID never
// changes and can be served without spawning another restic process, which is
// slow on remote repos (every invocation reopens the repo and loads the index).
//
// The cache lives in a RepoOrchestrator, which is rebuilt when the repo config
// changes, so a changed URI or credentials never serves stale entries. The
// zero value is ready to use.
type snapshotCache struct {
	once     sync.Once
	listings *lru.Cache[string, []*v1.LsEntry]
	diffs    *lru.Cache[string, []*v1.DiffEntry]
}

func (c *snapshotCache) init() {
	c.once.Do(func() {
		// lru.New only fails for a non-positive size.
		c.listings, _ = lru.New[string, []*v1.LsEntry](maxCachedListings)
		c.diffs, _ = lru.New[string, []*v1.DiffEntry](maxCachedDiffs)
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
	return c.listings.Get(listingKey(snapshotID, path))
}

func (c *snapshotCache) putListing(snapshotID, path string, entries []*v1.LsEntry) {
	if !isCacheableSnapshotID(snapshotID) {
		return
	}
	c.init()
	c.listings.Add(listingKey(snapshotID, path), entries)
}

func (c *snapshotCache) getDiff(from, to string) ([]*v1.DiffEntry, bool) {
	c.init()
	return c.diffs.Get(diffKey(from, to))
}

func (c *snapshotCache) putDiff(from, to string, entries []*v1.DiffEntry) {
	c.init()
	c.diffs.Add(diffKey(from, to), entries)
}
