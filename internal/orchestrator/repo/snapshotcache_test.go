package repo

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/test/helpers"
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
	t.Setenv("BACKREST_SNAPSHOT_VIEWER_CACHE_DIFFS", "5")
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
	t.Setenv("BACKREST_SNAPSHOT_VIEWER_CACHE_LISTINGS", "0")
	t.Setenv("BACKREST_SNAPSHOT_VIEWER_CACHE_DIFFS", "0")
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
	t.Setenv("BACKREST_SNAPSHOT_VIEWER_CACHE_LISTINGS", "2")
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

// preloadClient serves a fixed tree and counts how it is queried.
type preloadClient struct {
	RepoClient
	mu         sync.Mutex
	dirCalls   int
	recCalls   int
	tree       []*restic.LsEntry
	maxEntries int
}

func (c *preloadClient) ListDirectory(ctx context.Context, snapshotID, dirPath string, opts ...Option) ([]*restic.LsEntry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dirCalls++
	return []*restic.LsEntry{{Name: "x", Path: dirPath, Type: "dir"}}, nil
}

func (c *preloadClient) ListRecursive(ctx context.Context, snapshotID string, maxEntries int, opts ...Option) ([]*restic.LsEntry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recCalls++
	c.maxEntries = maxEntries
	if len(c.tree) > maxEntries {
		return nil, restic.ErrTooManyEntries
	}
	return c.tree, nil
}

func (c *preloadClient) counts() (dir, rec int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dirCalls, c.recCalls
}

var preloadTree = []*restic.LsEntry{
	{Name: "data", Path: "/data", Type: "dir"},
	{Name: "a", Path: "/data/a", Type: "dir"},
	{Name: "f1", Path: "/data/a/f1", Type: "file"},
	{Name: "empty", Path: "/data/empty", Type: "dir"},
	{Name: "f2", Path: "/data/f2", Type: "file"},
	{Name: "other", Path: "/other", Type: "dir"},
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for background preload")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func listedPaths(entries []*v1.LsEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

func TestSnapshotPreloadServesFoldersFromMemory(t *testing.T) {
	client := &preloadClient{tree: preloadTree}
	r := &RepoOrchestrator{repo: client}
	ctx := context.Background()
	const snap = "aaaaaaaabbbbbbbb"

	// The first (cache missing) request is served by restic and starts the preload.
	if _, err := r.ListSnapshotFiles(ctx, snap, "/"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := r.cache.preloaded.Get(snap); return ok })

	// Every other folder, with or without a trailing slash, is now served without restic.
	cases := map[string][]string{
		"/":            {"/data", "/other"},
		"/data/":       {"/data", "/data/a", "/data/empty", "/data/f2"},
		"/data/a/":     {"/data/a", "/data/a/f1"},
		"/data/empty/": {"/data/empty"},
		"/data/a":      {"/data/a", "/data/a/f1"},
	}
	for path, want := range cases {
		got, err := r.ListSnapshotFiles(ctx, snap, path)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(listedPaths(got), want) {
			t.Errorf("ListSnapshotFiles(%q) = %v, want %v", path, listedPaths(got), want)
		}
	}
	if dir, rec := client.counts(); dir != 1 || rec != 1 {
		t.Fatalf("expected 1 folder listing and 1 recursive listing, got %d and %d", dir, rec)
	}

	// The snapshot is preloaded only once.
	if _, err := r.ListSnapshotFiles(ctx, snap, "/unknown/"); err != nil {
		t.Fatal(err)
	}
	if _, rec := client.counts(); rec != 1 {
		t.Fatalf("expected a single preload, got %d", rec)
	}
}

func TestSnapshotPreloadSkipsLargeSnapshots(t *testing.T) {
	t.Setenv("BACKREST_SNAPSHOT_VIEWER_PRELOAD_MAX_ENTRIES", "3")
	client := &preloadClient{tree: preloadTree}
	r := &RepoOrchestrator{repo: client}
	ctx := context.Background()
	const snap = "aaaaaaaabbbbbbbb"

	if _, err := r.ListSnapshotFiles(ctx, snap, "/"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, rec := client.counts(); return rec == 1 })
	if client.maxEntries != 3 {
		t.Fatalf("preload limit = %d, want 3", client.maxEntries)
	}
	time.Sleep(50 * time.Millisecond)
	if _, ok := r.cache.preloaded.Get(snap); ok {
		t.Fatal("snapshot above the limit must not be preloaded")
	}
	// Folders still work on demand.
	if _, err := r.ListSnapshotFiles(ctx, snap, "/data/"); err != nil {
		t.Fatal(err)
	}
	if dir, _ := client.counts(); dir != 2 {
		t.Fatalf("expected on-demand listing for a large snapshot, got %d folder listings", dir)
	}
}

func TestSnapshotPreloadCanBeDisabled(t *testing.T) {
	t.Setenv("BACKREST_SNAPSHOT_VIEWER_PRELOAD_MAX_ENTRIES", "0")
	client := &preloadClient{tree: preloadTree}
	r := &RepoOrchestrator{repo: client}
	if _, err := r.ListSnapshotFiles(context.Background(), "aaaaaaaabbbbbbbb", "/"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, rec := client.counts(); rec != 0 {
		t.Fatalf("expected no preload when disabled, got %d", rec)
	}
}

// TestBuildListingIndexMatchesRestic checks, against real restic, that the
// folder index built from one recursive listing equals what a per-folder
// listing returns for every folder of the snapshot.
func TestBuildListingIndexMatchesRestic(t *testing.T) {
	ctx := context.Background()
	r := restic.NewRepo(helpers.ResticBinary(t), t.TempDir(), restic.WithFlags("--no-cache"), restic.WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	data := helpers.CreateTestData(t)
	if err := os.MkdirAll(filepath.Join(data, "nested", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "nested", "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := r.Backup(ctx, []string{data}, nil)
	if err != nil {
		t.Fatal(err)
	}

	all, err := r.ListRecursive(ctx, snap.SnapshotId, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	index := buildListingIndex(all)

	checked := 0
	for _, e := range all {
		if e.Type != "dir" {
			continue
		}
		_, want, err := r.ListDirectory(ctx, snap.SnapshotId, e.Path+"/")
		if err != nil {
			t.Fatal(err)
		}
		var wantPaths []string
		for _, w := range want {
			wantPaths = append(wantPaths, w.Path)
		}
		if got := listedPaths(index[normalizeListingPath(e.Path)]); !slices.Equal(got, wantPaths) {
			t.Errorf("folder %q: index = %v, restic = %v", e.Path, got, wantPaths)
		}
		checked++
	}
	if checked < 3 {
		t.Fatalf("expected several folders, checked %d", checked)
	}
	_, want, err := r.ListDirectory(ctx, snap.SnapshotId, "/")
	if err != nil {
		t.Fatal(err)
	}
	var wantRoot []string
	for _, w := range want {
		wantRoot = append(wantRoot, w.Path)
	}
	if got := listedPaths(index["/"]); !slices.Equal(got, wantRoot) {
		t.Errorf("root: index = %v, restic = %v", got, wantRoot)
	}
}
