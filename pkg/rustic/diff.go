package rustic

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/garethgeorge/backrest/pkg/restic"
)

// Diff runs `rustic diff snapshotA snapshotB` and calls onChange for every changed path,
// streaming the output. rustic has no JSON mode for diff; it prints `<modifier>    "<path>"`
// per change (the path Rust-Debug-quoted and relative to the snapshot root) followed by a
// statistics block. Unlike restic, directory paths carry no trailing "/".
func (r *Repo) Diff(ctx context.Context, snapshotA, snapshotB string, onChange func(restic.DiffChange), opts ...GenericOption) error {
	cmd := r.commandWithContext(ctx, []string{"diff"}, []string{snapshotA, snapshotB}, opts...)
	errorCollector := errorMessageCollector{}
	// stdout is deliberately not mirrored to the operation log — it can be enormous.
	r.handleOutput(cmd, withStdErrTo(&errorCollector))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("diff: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}

	parseErr := parseDiffText(stdout, onChange)
	if parseErr != nil {
		_, _ = io.Copy(io.Discard, stdout) // let rustic finish writing so Wait can't block on a full pipe
	}
	if err := cmd.Wait(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}
	if parseErr != nil {
		return errorCollector.AddCmdOutputToError(cmd, fmt.Errorf("parsing diff output: %w", parseErr))
	}
	return nil
}

// parseDiffText reads rustic's text diff output. Lines that aren't a modifier followed by a
// quoted path (the header, the statistics block) are skipped.
func parseDiffText(output io.Reader, onChange func(restic.DiffChange)) error {
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		modifier, quoted, ok := strings.Cut(scanner.Text(), " ")
		if !ok || !isDiffModifier(modifier) {
			continue
		}
		path, ok := unquoteRustDebug(strings.TrimSpace(quoted))
		if !ok || path == "" {
			continue
		}
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		onChange(restic.DiffChange{Path: path, Modifier: modifier})
	}
	return scanner.Err()
}

func isDiffModifier(s string) bool {
	if s == "+" || s == "-" {
		return true
	}
	return s != "" && strings.Trim(s, "MTU?") == "" && strings.ContainsAny(s, "MTU")
}

// unquoteRustDebug reverses Rust's `{:?}` formatting of a path: a double-quoted string with
// `\\`, `\"`, `\'`, `\n`, `\r`, `\t`, `\0`, `\u{HEX}` and — for non-UTF-8 bytes — `\xHH` escapes.
func unquoteRustDebug(s string) (string, bool) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", false
	}
	s = s[1 : len(s)-1]
	if !strings.Contains(s, `\`) {
		return s, true
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(s) {
			return "", false
		}
		switch s[i] {
		case '\\', '"', '\'':
			b.WriteByte(s[i])
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '0':
			b.WriteByte(0)
		case 'x':
			if i+2 >= len(s) {
				return "", false
			}
			v, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil {
				return "", false
			}
			b.WriteByte(byte(v))
			i += 2
		case 'u':
			end := strings.IndexByte(s[i:], '}')
			if i+1 >= len(s) || s[i+1] != '{' || end < 0 {
				return "", false
			}
			v, err := strconv.ParseUint(s[i+2:i+end], 16, 32)
			if err != nil || !utf8.ValidRune(rune(v)) {
				return "", false
			}
			b.WriteRune(rune(v))
			i += end
		default:
			return "", false
		}
	}
	return b.String(), true
}
