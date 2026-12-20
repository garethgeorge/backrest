// Package snapshotdiff indexes a snapshot diff for directory-at-a-time browsing and keeps the
// most recent ones in memory, so a large diff (millions of changed paths) is computed once and
// then served a page of one directory at a time instead of shipped to the browser whole.
package snapshotdiff

import (
	"sort"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

type entry struct {
	path   string // never ends in "/" (restic's directory marker is folded into isDir)
	isDir  bool
	change v1.DiffEntry_Change
}

// Index is a whole diff, sorted by path so each directory's descendants are one contiguous range.
type Index struct {
	entries       []entry
	totalAdded    int64
	totalRemoved  int64
	totalModified int64
}

// Builder accumulates DiffChanges as the engine streams them.
type Builder struct {
	idx Index
}

// Add records one change. Modifiers that aren't a change (an empty or unknown column) are ignored.
func (b *Builder) Add(c restic.DiffChange) {
	change := changeForModifier(c.Modifier)
	if change == v1.DiffEntry_CHANGE_UNKNOWN {
		return
	}
	path := strings.TrimSpace(c.Path)
	isDir := strings.HasSuffix(path, "/")
	path = strings.TrimRight(path, "/")
	if path == "" {
		return
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	switch change {
	case v1.DiffEntry_CHANGE_ADDED:
		b.idx.totalAdded++
	case v1.DiffEntry_CHANGE_REMOVED:
		b.idx.totalRemoved++
	default:
		b.idx.totalModified++
	}
	b.idx.entries = append(b.idx.entries, entry{path: path, isDir: isDir, change: change})
}

// Build sorts the accumulated changes and returns the finished Index. The Builder must not be reused.
func (b *Builder) Build() *Index {
	sort.Slice(b.idx.entries, func(i, j int) bool { return b.idx.entries[i].path < b.idx.entries[j].path })
	return &b.idx
}

// changeForModifier maps a diff modifier column to a change type: "+" added, "-" removed, and
// any combination containing M (content), T (type) or U (metadata) — e.g. "M?" for suspected
// bitrot — modified.
func changeForModifier(m string) v1.DiffEntry_Change {
	switch {
	case m == "+":
		return v1.DiffEntry_CHANGE_ADDED
	case m == "-":
		return v1.DiffEntry_CHANGE_REMOVED
	case m != "" && strings.Trim(m, "MTU?") == "" && strings.ContainsAny(m, "MTU"):
		return v1.DiffEntry_CHANGE_MODIFIED
	}
	return v1.DiffEntry_CHANGE_UNKNOWN
}

// Listing returns page [offset, offset+limit) of dir's direct children — directories first, then
// by name — with the whole diff's totals. A child is a directory when the engine marked it as one
// or something deeper sits under it; a directory's change is the one type all of its entries
// share, otherwise CHANGE_MIXED.
func (idx *Index) Listing(dir string, offset, limit int) *v1.DiffSnapshotsResponse {
	prefix := strings.TrimRight(dir, "/") + "/"
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	start := sort.Search(len(idx.entries), func(i int) bool { return idx.entries[i].path >= prefix })

	var children []*v1.DiffEntry
	byName := map[string]*v1.DiffEntry{}
	for _, e := range idx.entries[start:] {
		if !strings.HasPrefix(e.path, prefix) {
			break
		}
		name, _, deeper := strings.Cut(e.path[len(prefix):], "/")
		if name == "" {
			continue
		}
		isDir := deeper || e.isDir
		if node, ok := byName[name]; ok {
			node.IsDir = node.IsDir || isDir
			if node.Change != e.change {
				node.Change = v1.DiffEntry_CHANGE_MIXED
			}
			continue
		}
		node := &v1.DiffEntry{Name: name, Path: prefix + name, IsDir: isDir, Change: e.change}
		byName[name] = node
		children = append(children, node)
	}

	sort.SliceStable(children, func(i, j int) bool {
		a, b := children[i], children[j]
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		return a.Name < b.Name
	})

	total := len(children)
	offset = min(max(offset, 0), total)
	end := min(offset+max(limit, 0), total)
	return &v1.DiffSnapshotsResponse{
		TotalAdded:    idx.totalAdded,
		TotalRemoved:  idx.totalRemoved,
		TotalModified: idx.totalModified,
		Entries:       children[offset:end],
		TotalEntries:  int32(total),
	}
}
