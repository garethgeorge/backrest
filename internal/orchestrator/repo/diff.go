package repo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
)

// snapshotIDPattern matches full or abbreviated hex snapshot IDs. Snapshot IDs
// are passed as positional arguments, so anything else (e.g. a value starting
// with "-") is rejected rather than handed to the CLI.
var snapshotIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{1,64}$`)

// rusticDiffLine matches a change line printed by `rustic diff`, e.g.
//
//	M    "src/file.txt"
//
// Paths are printed in Rust's debug format (double quoted, escaped).
var rusticDiffLine = regexp.MustCompile(`^([-+=MUT?])\s+(".*")$`)

const maxDiffErrorOutput = 4096

// ErrInvalidSnapshotID is returned by Diff for a malformed snapshot ID.
var ErrInvalidSnapshotID = errors.New("invalid snapshot id")

// Diff lists the paths that changed between two snapshots of the repo.
// It runs the engine's diff command and parses its engine-specific output.
// NOTE: this function does not lock the repo.
func (r *RepoOrchestrator) Diff(ctx context.Context, fromSnapshotID, toSnapshotID string) ([]*v1.DiffEntry, error) {
	for _, id := range []string{fromSnapshotID, toSnapshotID} {
		if !snapshotIDPattern.MatchString(id) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidSnapshotID, id)
		}
	}

	if cached, ok := r.cache.getDiff(fromSnapshotID, toSnapshotID); ok {
		return cached, nil
	}

	var args []string
	var parse func([]byte) []*v1.DiffEntry
	switch r.Engine() {
	case EngineRustic:
		// rustic diff is read-only and has no --no-lock flag.
		args = []string{"diff", fromSnapshotID, toSnapshotID}
		parse = parseRusticDiff
	default:
		args = []string{"diff", "--no-lock", "--json", fromSnapshotID, toSnapshotID}
		parse = parseResticDiff
	}

	ctx, flush := forwardResticLogs(ctx)
	defer flush()
	r.logger(ctx).Debug("diffing snapshots", zap.Strings("args", args))

	var out bytes.Buffer
	if err := r.repo.GenericCommand(restic.ContextWithLogger(ctx, &out), args); err != nil {
		outStr := strings.TrimSpace(out.String())
		if len(outStr) > maxDiffErrorOutput {
			outStr = outStr[:maxDiffErrorOutput] + "\n..."
		}
		return nil, fmt.Errorf("diff snapshots: %w\n\n%s", err, outStr)
	}
	entries := parse(out.Bytes())
	r.cache.putDiff(fromSnapshotID, toSnapshotID, entries)
	return entries, nil
}

func changeForModifier(modifier string) (v1.DiffChange, bool) {
	switch modifier {
	case "+":
		return v1.DiffChange_DIFF_CHANGE_ADDED, true
	case "-":
		return v1.DiffChange_DIFF_CHANGE_REMOVED, true
	case "M", "U", "T", "?":
		// content, metadata, type or unknown changes.
		return v1.DiffChange_DIFF_CHANGE_MODIFIED, true
	}
	return v1.DiffChange_DIFF_CHANGE_UNSPECIFIED, false
}

// parseResticDiff parses `restic diff --json` output: one JSON object per line,
// of which only "change" messages are of interest. Other lines (statistics,
// the logged command line, stderr) are ignored.
func parseResticDiff(output []byte) []*v1.DiffEntry {
	var entries []*v1.DiffEntry
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var msg struct {
			MessageType string `json:"message_type"`
			Path        string `json:"path"`
			Modifier    string `json:"modifier"`
		}
		if err := json.Unmarshal(line, &msg); err != nil || msg.MessageType != "change" || msg.Path == "" {
			continue
		}
		change, ok := changeForModifier(msg.Modifier)
		if !ok {
			continue
		}
		entries = append(entries, &v1.DiffEntry{Path: msg.Path, Change: change})
	}
	return entries
}

// parseRusticDiff parses the text output of `rustic diff`. Identical entries
// ("=") and all non-change lines (log messages, summary) are ignored.
func parseRusticDiff(output []byte) []*v1.DiffEntry {
	var entries []*v1.DiffEntry
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		m := rusticDiffLine.FindStringSubmatch(strings.TrimRight(scanner.Text(), "\r"))
		if m == nil {
			continue
		}
		change, ok := changeForModifier(m[1])
		if !ok {
			continue
		}
		path, err := unquoteRustDebugString(m[2])
		if err != nil || path == "" {
			continue
		}
		entries = append(entries, &v1.DiffEntry{Path: path, Change: change})
	}
	return entries
}

// unquoteRustDebugString reverses Rust's `{:?}` formatting of a string/path:
// a double-quoted string using \\, \", \', \n, \r, \t, \0 and \u{XXXX} escapes.
func unquoteRustDebugString(s string) (string, error) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", fmt.Errorf("not a quoted string: %q", s)
	}
	s = s[1 : len(s)-1]
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(s) {
			return "", fmt.Errorf("dangling escape in %q", s)
		}
		switch s[i+1] {
		case '\\', '"', '\'':
			b.WriteByte(s[i+1])
			i += 2
		case 'n':
			b.WriteByte('\n')
			i += 2
		case 'r':
			b.WriteByte('\r')
			i += 2
		case 't':
			b.WriteByte('\t')
			i += 2
		case '0':
			b.WriteByte(0)
			i += 2
		case 'u':
			end := strings.IndexByte(s[i:], '}')
			if i+2 >= len(s) || s[i+2] != '{' || end < 0 {
				return "", fmt.Errorf("bad unicode escape in %q", s)
			}
			code, err := strconv.ParseUint(s[i+3:i+end], 16, 32)
			if err != nil || !utf8.ValidRune(rune(code)) {
				return "", fmt.Errorf("bad unicode escape in %q", s)
			}
			b.WriteRune(rune(code))
			i += end + 1
		default:
			return "", fmt.Errorf("unknown escape \\%c in %q", s[i+1], s)
		}
	}
	return b.String(), nil
}
