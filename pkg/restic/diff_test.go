package restic

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/garethgeorge/backrest/test/helpers"
)

func TestParseDiffJSON(t *testing.T) {
	out := strings.Join([]string{
		`{"message_type":"change","path":"/a/new.txt","modifier":"+"}`,
		`{"message_type":"change","path":"/a/dir/","modifier":"-"}`,
		`{"message_type":"change","path":"/a/rot.bin","modifier":"M?"}`,
		`not json, e.g. a warning`,
		``,
		`{"message_type":"statistics","source_snapshot":"aaaa","target_snapshot":"bbbb"}`,
	}, "\n")
	var got []DiffChange
	if err := parseDiffJSON(strings.NewReader(out), func(c DiffChange) { got = append(got, c) }); err != nil {
		t.Fatal(err)
	}
	want := []DiffChange{{"/a/new.txt", "+"}, {"/a/dir/", "-"}, {"/a/rot.bin", "M?"}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("change %d: got %v, want %v", i, got[i], want[i])
		}
	}
}

func TestDiff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := NewRepo(helpers.ResticBinary(t), t.TempDir(), WithFlags("--no-cache"), WithEnv("RESTIC_PASSWORD=test"))
	if err := r.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}

	src, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("keep.txt", "unchanged")
	write("gone.txt", "removed later")
	write("edit.txt", "v1")
	first, err := r.Backup(ctx, []string{src}, nil)
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}

	if err := os.Remove(filepath.Join(src, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write("edit.txt", "v2 with different content")
	write(`new "file".txt`, "added")
	if err := os.Mkdir(filepath.Join(src, "emptydir"), 0755); err != nil {
		t.Fatal(err)
	}
	second, err := r.Backup(ctx, []string{src}, nil)
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}

	got := map[string]string{}
	if err := r.Diff(ctx, first.SnapshotId, second.SnapshotId, func(c DiffChange) { got[c.Path] = c.Modifier }); err != nil {
		t.Fatalf("diff: %v", err)
	}
	snapSrc := filepath.ToSlash(src)
	for path, mod := range map[string]string{
		snapSrc + "/gone.txt":       "-",
		snapSrc + "/edit.txt":       "M",
		snapSrc + `/new "file".txt`: "+",
		snapSrc + "/emptydir/":      "+",
	} {
		if got[path] != mod {
			t.Errorf("%s: got modifier %q, want %q (all changes: %v)", path, got[path], mod, got)
		}
	}
	if _, ok := got[snapSrc+"/keep.txt"]; ok {
		t.Errorf("unchanged keep.txt reported as changed")
	}
}
