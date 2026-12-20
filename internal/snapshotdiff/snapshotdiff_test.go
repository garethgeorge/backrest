package snapshotdiff

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

func build(changes ...restic.DiffChange) *Index {
	var b Builder
	for _, c := range changes {
		b.Add(c)
	}
	return b.Build()
}

func ch(path, mod string) restic.DiffChange { return restic.DiffChange{Path: path, Modifier: mod} }

func names(r *v1.DiffSnapshotsResponse) []string {
	var out []string
	for _, e := range r.Entries {
		out = append(out, e.Name)
	}
	return out
}

func TestBuilderCountsEveryModifier(t *testing.T) {
	idx := build(ch("/a", "+"), ch("/b", "-"), ch("/c", "M"), ch("/d", "T"), ch("/e", "M?"), ch("/f", "U"), ch("/g", "?"), ch("/h", "="))
	r := idx.Listing("/", 0, 100)
	if r.TotalAdded != 1 || r.TotalRemoved != 1 || r.TotalModified != 4 {
		t.Fatalf("totals = %d/%d/%d, want 1/1/4", r.TotalAdded, r.TotalRemoved, r.TotalModified)
	}
	if r.TotalEntries != 6 {
		t.Fatalf("got %d entries (%v), want 6 — '?' and '=' alone aren't changes", r.TotalEntries, names(r))
	}
}

func TestListingReturnsDirectChildrenOnly(t *testing.T) {
	idx := build(ch("/dir/a.txt", "+"), ch("/other/b.txt", "-"), ch("/dir-sibling.txt", "+"))
	r := idx.Listing("/dir", 0, 100)
	if len(r.Entries) != 1 || r.Entries[0].Path != "/dir/a.txt" || r.Entries[0].IsDir {
		t.Fatalf("got %v", r.Entries)
	}
	if got := idx.Listing("/nope/", 0, 100); len(got.Entries) != 0 {
		t.Fatalf("missing dir returned %v", got.Entries)
	}
	if a, b := names(idx.Listing("", 0, 100)), names(idx.Listing("/", 0, 100)); len(a) != len(b) {
		t.Fatalf(`"" and "/" differ: %v vs %v`, a, b)
	}
}

func TestListingDirFromTrailingSlashOrDescendants(t *testing.T) {
	// rustic paths arrive without a leading slash; restic marks directories with a trailing one.
	idx := build(ch("dir/nested/file.txt", "+"), ch("/empty/", "+"), ch("/file.txt", "-"))
	r := idx.Listing("/", 0, 100)
	want := []struct {
		name  string
		isDir bool
	}{{"dir", true}, {"empty", true}, {"file.txt", false}}
	for i, w := range want {
		if r.Entries[i].Name != w.name || r.Entries[i].IsDir != w.isDir {
			t.Errorf("entry %d = %v, want %+v", i, r.Entries[i], w)
		}
	}
}

func TestListingRollsUpDirectoryChange(t *testing.T) {
	idx := build(ch("/same/a", "+"), ch("/same/b", "+"), ch("/mixed/a", "+"), ch("/mixed/b", "-"))
	r := idx.Listing("/", 0, 100)
	if r.Entries[0].Name != "mixed" || r.Entries[0].Change != v1.DiffEntry_CHANGE_MIXED {
		t.Errorf("mixed = %v", r.Entries[0])
	}
	if r.Entries[1].Name != "same" || r.Entries[1].Change != v1.DiffEntry_CHANGE_ADDED {
		t.Errorf("same = %v", r.Entries[1])
	}
}

func TestListingSortsDirsFirstThenCaseInsensitively(t *testing.T) {
	idx := build(ch("/zfile", "+"), ch("/Afile", "+"), ch("/zdir/x", "+"), ch("/Adir/x", "+"), ch("/bfile", "+"))
	got := names(idx.Listing("/", 0, 100))
	want := []string{"Adir", "zdir", "Afile", "bfile", "zfile"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestListingPages(t *testing.T) {
	idx := build(ch("/a", "+"), ch("/b", "+"), ch("/c", "-"), ch("/d", "M"))
	r := idx.Listing("/", 1, 2)
	if r.TotalEntries != 4 || len(r.Entries) != 2 || r.Entries[0].Name != "b" || r.Entries[1].Name != "c" {
		t.Fatalf("page = %v (total %d)", names(r), r.TotalEntries)
	}
	if got := idx.Listing("/", 10, 2); len(got.Entries) != 0 || got.TotalEntries != 4 {
		t.Fatalf("past-the-end page = %v", names(got))
	}
}

func TestCacheSharesConcurrentBuildsAndReusesResult(t *testing.T) {
	c := NewCache(time.Minute)
	var builds atomic.Int32
	release := make(chan struct{})
	buildFn := func() (*Index, error) {
		builds.Add(1)
		<-release
		return build(ch("/a", "+")), nil
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Get("k", buildFn); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if _, err := c.Get("k", buildFn); err != nil {
		t.Fatal(err)
	}
	if n := builds.Load(); n != 1 {
		t.Fatalf("built %d times, want 1", n)
	}
}

func TestCacheDoesNotKeepFailuresAndExpires(t *testing.T) {
	c := NewCache(20 * time.Millisecond)
	if _, err := c.Get("k", func() (*Index, error) { return nil, errors.New("boom") }); err == nil {
		t.Fatal("want error")
	}
	calls := 0
	ok := func() (*Index, error) { calls++; return build(), nil }
	if _, err := c.Get("k", ok); err != nil || calls != 1 {
		t.Fatalf("failure was cached: calls=%d err=%v", calls, err)
	}
	time.Sleep(60 * time.Millisecond)
	if _, err := c.Get("k", ok); err != nil || calls != 2 {
		t.Fatalf("entry didn't expire: calls=%d", calls)
	}
}
