package rustic

import (
	"strings"
	"testing"

	"github.com/garethgeorge/backrest/pkg/restic"
)

func TestParseDiffText(t *testing.T) {
	out := strings.Join([]string{
		`comparing snapshot aaaa:/ with bbbb:/`,
		`+    "home/u/new.txt"`,
		`-    "home/u/gone dir"`,
		`M    "/home/u/abs.txt"`,
		`U    "home/u/quote \"x\".txt"`,
		`T    "home/u/tab\there"`,
		`?    "home/u/not-a-change"`,
		``,
		`Files   : 1 =, 1 +, 0 -, 1 ~, 0 *`,
	}, "\n")
	var got []restic.DiffChange
	if err := parseDiffText(strings.NewReader(out), func(c restic.DiffChange) { got = append(got, c) }); err != nil {
		t.Fatal(err)
	}
	want := []restic.DiffChange{
		{Path: "/home/u/new.txt", Modifier: "+"},
		{Path: "/home/u/gone dir", Modifier: "-"},
		{Path: "/home/u/abs.txt", Modifier: "M"},
		{Path: `/home/u/quote "x".txt`, Modifier: "U"},
		{Path: "/home/u/tab\there", Modifier: "T"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("change %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestUnquoteRustDebug(t *testing.T) {
	for in, want := range map[string]string{
		`"plain"`:           "plain",
		`"a\\b"`:            `a\b`,
		`"it\'s"`:           "it's",
		`"nl\nend"`:         "nl\nend",
		`"\u{1f600} smile"`: "\U0001F600 smile",
		`"bad\x80byte"`:     "bad\x80byte",
	} {
		got, ok := unquoteRustDebug(in)
		if !ok || got != want {
			t.Errorf("unquoteRustDebug(%s) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{`unquoted`, `"trailing\"`, `"\q"`, `"\u{zz}"`, `"\x8"`} {
		if _, ok := unquoteRustDebug(in); ok {
			t.Errorf("unquoteRustDebug(%s) accepted malformed input", in)
		}
	}
}
