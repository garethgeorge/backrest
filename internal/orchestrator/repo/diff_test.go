package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/test/helpers"
)

func diffEntriesToStrings(entries []*v1.DiffEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Change.String()+" "+e.Path)
	}
	return out
}

func assertDiffEntries(t *testing.T, got []*v1.DiffEntry, want []string) {
	t.Helper()
	gotStrs := diffEntriesToStrings(got)
	sort.Strings(gotStrs)
	sort.Strings(want)
	if strings.Join(gotStrs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unexpected diff entries\ngot:\n  %s\nwant:\n  %s", strings.Join(gotStrs, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestParseResticDiff(t *testing.T) {
	// Output of `restic diff --json`, mixed with the logged command line and stderr.
	output := `command: "/usr/bin/restic diff --no-lock --json 1d4b3862 e9f39847"
{"message_type":"change","path":"/src/del.txt","modifier":"-"}
{"message_type":"change","path":"/src/mod.txt","modifier":"M"}
{"message_type":"change","path":"/src/new file.txt","modifier":"+"}
{"message_type":"change","path":"/src/meta.txt","modifier":"U"}
{"message_type":"change","path":"/src/newdir/","modifier":"+"}
{"message_type":"statistics","source_snapshot":"1d4b3862","target_snapshot":"e9f39847","changed_files":1,"added":{"files":2,"dirs":1,"others":0,"data_blobs":3,"tree_blobs":3,"bytes":2261},"removed":{"files":2,"dirs":1,"others":0,"data_blobs":3,"tree_blobs":3,"bytes":2241}}
Tree Blobs:      3 new,     3 removed
{not json
`
	assertDiffEntries(t, parseResticDiff([]byte(output)), []string{
		"DIFF_CHANGE_REMOVED /src/del.txt",
		"DIFF_CHANGE_MODIFIED /src/mod.txt",
		"DIFF_CHANGE_ADDED /src/new file.txt",
		"DIFF_CHANGE_MODIFIED /src/meta.txt",
		"DIFF_CHANGE_ADDED /src/newdir/",
	})
}

func TestParseRusticDiff(t *testing.T) {
	// Output of `rustic diff` (v0.12), including log lines and the summary.
	output := `command: "/usr/bin/rustic diff 13f4c388 434a4106"
[INFO] repository local:/tmp/repo: password is correct.
[INFO] comparing 13f4c388: (13f4c388) with 434a4106: (434a4106)
-    "src/del.txt"
M    "src/mod.txt"
+    "src/new file.txt"
+    "src/quote\"d\\name\u{e9}.txt"
=    "src/same.txt"
T    "src/type"
Files   : 1 =, 2 +, 2 -, 1 M, 0 U
Dirs    : 1 =, 1 +, 1 -, 0 M, 0 U
`
	assertDiffEntries(t, parseRusticDiff([]byte(output)), []string{
		"DIFF_CHANGE_REMOVED src/del.txt",
		"DIFF_CHANGE_MODIFIED src/mod.txt",
		"DIFF_CHANGE_ADDED src/new file.txt",
		"DIFF_CHANGE_ADDED src/quote\"d\\nameé.txt",
		"DIFF_CHANGE_MODIFIED src/type",
	})
}

func TestUnquoteRustDebugString(t *testing.T) {
	tcs := []struct {
		in, want string
		wantErr  bool
	}{
		{in: `"plain"`, want: "plain"},
		{in: `"a\tb\nc\r\0"`, want: "a\tb\nc\r\x00"},
		{in: `"it\'s \"q\" \\"`, want: `it's "q" \`},
		{in: `"\u{1f600}x"`, want: "\U0001f600x"},
		{in: `unquoted`, wantErr: true},
		{in: `"bad \x"`, wantErr: true},
		{in: `"bad \u{zz}"`, wantErr: true},
		{in: `"dangling \"`, wantErr: true},
	}
	for _, tc := range tcs {
		got, err := unquoteRustDebugString(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("unquoteRustDebugString(%s) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("unquoteRustDebugString(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDiffRejectsInvalidSnapshotIDs(t *testing.T) {
	r := &RepoOrchestrator{} // the ID check happens before the repo is used
	for _, ids := range [][2]string{{"--help", "abcd"}, {"abcd", ""}, {"abcd", "latest"}, {"ab cd", "abcd"}} {
		if _, err := r.Diff(context.Background(), ids[0], ids[1]); !errors.Is(err, ErrInvalidSnapshotID) {
			t.Errorf("Diff(%q, %q) error = %v, want ErrInvalidSnapshotID", ids[0], ids[1], err)
		}
	}
}

func TestDiff(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("path expectations assume a POSIX filesystem")
	}

	for _, engine := range []Engine{EngineRestic, EngineRustic} {
		t.Run(string(engine), func(t *testing.T) {
			t.Parallel()
			var bin string
			if engine == EngineRustic {
				bin = helpers.RusticBinary(t)
			} else {
				bin = helpers.ResticBinary(t)
			}

			tmp := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
				tmp = resolved
			}
			srcDir := filepath.Join(tmp, "src")
			write := func(name, content string) {
				t.Helper()
				p := filepath.Join(srcDir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			write("keep.txt", "keep")
			write("mod.txt", "before")
			write("del.txt", "gone soon")

			repoProto := &v1.Repo{
				Id:       "diff-test",
				Engine:   engine.ToProto(),
				Uri:      filepath.Join(tmp, "repo"),
				Password: "test",
				Flags:    []string{"--no-cache"},
			}
			rorch, err := NewRepoOrchestratorWithEngine(&v1.Config{Instance: "test"}, repoProto, engine, bin)
			if err != nil {
				t.Fatalf("NewRepoOrchestratorWithEngine: %v", err)
			}
			ctx := context.Background()
			if err := rorch.Init(ctx, nil); err != nil {
				t.Fatalf("Init: %v", err)
			}
			plan := &v1.Plan{Id: "plan", Repo: repoProto.Id, Paths: []string{srcDir}}

			sum1, err := rorch.Backup(ctx, plan, plan.Paths, false, nil)
			if err != nil {
				t.Fatalf("first Backup: %v", err)
			}

			write("mod.txt", "after, with different length")
			write("new file.txt", "new")
			if err := os.Remove(filepath.Join(srcDir, "del.txt")); err != nil {
				t.Fatal(err)
			}

			sum2, err := rorch.Backup(ctx, plan, plan.Paths, false, nil)
			if err != nil {
				t.Fatalf("second Backup: %v", err)
			}

			entries, err := rorch.Diff(ctx, sum1.SnapshotId, sum2.SnapshotId)
			if err != nil {
				t.Fatalf("Diff: %v", err)
			}

			// Paths are engine-specific (restic: absolute, rustic: as backed up),
			// so compare by file name.
			got := map[string]v1.DiffChange{}
			for _, e := range entries {
				got[filepath.Base(strings.TrimSuffix(e.Path, "/"))] = e.Change
			}
			want := map[string]v1.DiffChange{
				"mod.txt":      v1.DiffChange_DIFF_CHANGE_MODIFIED,
				"new file.txt": v1.DiffChange_DIFF_CHANGE_ADDED,
				"del.txt":      v1.DiffChange_DIFF_CHANGE_REMOVED,
			}
			for name, change := range want {
				if got[name] != change {
					t.Errorf("%s: got change %v, want %v (all entries: %v)", name, got[name], change, diffEntriesToStrings(entries))
				}
			}
			if _, ok := got["keep.txt"]; ok {
				t.Errorf("unchanged keep.txt reported as changed: %v", diffEntriesToStrings(entries))
			}
		})
	}
}
