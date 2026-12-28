package repo

import (
	"context"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

// countingLsClient counts ListDirectory calls; all other RepoClient methods
// are left unimplemented (nil embedded interface) as they must not be used.
type countingLsClient struct {
	RepoClient
	calls int
}

func (c *countingLsClient) ListDirectory(ctx context.Context, snapshotID, dirPath string, opts ...Option) ([]*restic.LsEntry, error) {
	c.calls++
	return []*restic.LsEntry{{Name: "file-" + snapshotID, Path: dirPath + "/file", Type: "file"}}, nil
}

func TestListSnapshotFilesIsCached(t *testing.T) {
	client := &countingLsClient{}
	r := &RepoOrchestrator{repo: client}
	ctx := context.Background()
	const snap = "aaaaaaaabbbbbbbb"

	first, err := r.ListSnapshotFiles(ctx, snap, "/data")
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.ListSnapshotFiles(ctx, snap, "/data")
	if err != nil {
		t.Fatal(err)
	}
	if client.calls != 1 {
		t.Fatalf("expected 1 restic call for a repeated listing, got %d", client.calls)
	}
	if len(first) != 1 || len(second) != 1 || first[0].Name != second[0].Name {
		t.Fatalf("cached listing differs: %v vs %v", first, second)
	}

	// A different path or snapshot is a different cache entry.
	if _, err := r.ListSnapshotFiles(ctx, snap, "/other"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ListSnapshotFiles(ctx, "ccccccccdddddddd", "/data"); err != nil {
		t.Fatal(err)
	}
	if client.calls != 3 {
		t.Fatalf("expected 3 restic calls for 3 distinct listings, got %d", client.calls)
	}
}

func TestListSnapshotFilesDoesNotCacheMovingIDs(t *testing.T) {
	client := &countingLsClient{}
	r := &RepoOrchestrator{repo: client}
	ctx := context.Background()

	// "latest" and very short prefixes can resolve to different snapshots over time.
	for _, id := range []string{"latest", "abc"} {
		for i := 0; i < 2; i++ {
			if _, err := r.ListSnapshotFiles(ctx, id, "/data"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if client.calls != 4 {
		t.Fatalf("expected no caching for moving IDs (4 calls), got %d", client.calls)
	}
}

func TestSnapshotCacheDiffs(t *testing.T) {
	var c snapshotCache
	if _, ok := c.getDiff("aaaaaaaa", "bbbbbbbb"); ok {
		t.Fatal("unexpected hit on empty cache")
	}
	entries := []*v1.DiffEntry{{Path: "/a", Change: v1.DiffChange_DIFF_CHANGE_ADDED}}
	c.putDiff("aaaaaaaa", "bbbbbbbb", entries)
	got, ok := c.getDiff("aaaaaaaa", "bbbbbbbb")
	if !ok || len(got) != 1 || got[0].Path != "/a" {
		t.Fatalf("expected cached diff, got %v (ok=%v)", got, ok)
	}
	// Diff direction matters.
	if _, ok := c.getDiff("bbbbbbbb", "aaaaaaaa"); ok {
		t.Fatal("reversed diff must not hit the cache")
	}
	// An empty (no changes) result is cached too.
	c.putDiff("cccccccc", "dddddddd", nil)
	if _, ok := c.getDiff("cccccccc", "dddddddd"); !ok {
		t.Fatal("empty diff should be cached")
	}
}

func TestSnapshotCacheIsBounded(t *testing.T) {
	t.Setenv("BACKREST_SNAPSHOT_CACHE_DIFFS", "5")
	const maxCachedDiffs = 5
	var c snapshotCache
	for i := 0; i < maxCachedDiffs+10; i++ {
		c.putDiff("aaaaaaaa", string(rune('a'+i%26))+string(rune('0'+i/26))+"bbbbbbb", nil)
	}
	if n := c.diffs.Len(); n != maxCachedDiffs {
		t.Fatalf("expected diff cache to be capped at %d, got %d", maxCachedDiffs, n)
	}
}

func TestSnapshotCacheCanBeDisabled(t *testing.T) {
	t.Setenv("BACKREST_SNAPSHOT_CACHE_LISTINGS", "0")
	t.Setenv("BACKREST_SNAPSHOT_CACHE_DIFFS", "0")
	client := &countingLsClient{}
	r := &RepoOrchestrator{repo: client}
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if _, err := r.ListSnapshotFiles(ctx, "aaaaaaaabbbbbbbb", "/data"); err != nil {
			t.Fatal(err)
		}
	}
	if client.calls != 2 {
		t.Fatalf("expected no caching when disabled (2 calls), got %d", client.calls)
	}
	r.cache.putDiff("aaaaaaaa", "bbbbbbbb", nil)
	if _, ok := r.cache.getDiff("aaaaaaaa", "bbbbbbbb"); ok {
		t.Fatal("diff cache should be disabled")
	}
}

func TestSnapshotCacheListingsSizeFromEnv(t *testing.T) {
	t.Setenv("BACKREST_SNAPSHOT_CACHE_LISTINGS", "2")
	client := &countingLsClient{}
	r := &RepoOrchestrator{repo: client}
	ctx := context.Background()
	// Three distinct listings in a cache of 2: the oldest is evicted.
	for _, p := range []string{"/a", "/b", "/c", "/a"} {
		if _, err := r.ListSnapshotFiles(ctx, "aaaaaaaabbbbbbbb", p); err != nil {
			t.Fatal(err)
		}
	}
	if client.calls != 4 {
		t.Fatalf("expected /a to be evicted and re-fetched (4 calls), got %d", client.calls)
	}
}
