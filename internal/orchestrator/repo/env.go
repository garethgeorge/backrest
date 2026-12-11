package repo

import "github.com/garethgeorge/backrest/internal/secret"

// ExpandEnv expands ${VAR} and ${file:/path} secret references in s, returning
// s unchanged if expansion fails. Prefer secret.Expand when errors should be surfaced.
func ExpandEnv(s string) string {
	expanded, err := secret.Expand(s)
	if err != nil {
		return s
	}
	return expanded
}
