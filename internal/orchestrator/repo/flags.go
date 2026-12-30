package repo

import (
	"fmt"
	"runtime"
	"strings"
	"unicode"

	"github.com/google/shlex"
)

func splitFlags(s string) ([]string, error) {
	return splitFlagsForOS(s, runtime.GOOS)
}

func splitFlagsForOS(s, goos string) ([]string, error) {
	if goos != "windows" {
		return shlex.Split(s)
	}
	return splitWindowsFlags(s)
}

// splitWindowsFlags splits a flag string on whitespace while honoring single
// and double quotes and preserving backslashes literally so Windows paths such
// as C:\Users\me\exclude.txt and \\server\share\exclude.txt are not mangled.
func splitWindowsFlags(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	inToken := false

	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}

	if quote != 0 {
		return nil, fmt.Errorf("EOF found when expecting closing quote")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}
