package restic

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExpandBackupPaths(t *testing.T) {
	base := t.TempDir()
	jail1Etc := filepath.Join(base, "jail1", "etc")
	jail2Etc := filepath.Join(base, "jail2", "etc")
	literalBracket := filepath.Join(base, "movie [2024].txt")

	for _, dir := range []string{jail1Etc, jail2Etc} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(literalBracket, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("expands matching glob", func(t *testing.T) {
		pattern := filepath.Join(base, "*", "etc")
		got, err := expandBackupPaths([]string{pattern})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{jail1Etc, jail2Etc}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("preserves literal path containing glob characters", func(t *testing.T) {
		got, err := expandBackupPaths([]string{literalBracket})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(got, []string{literalBracket}) {
			t.Fatalf("got %v, want [%s]", got, literalBracket)
		}
	})

	t.Run("fails when glob matches nothing", func(t *testing.T) {
		pattern := filepath.Join(base, "*", "missing")
		_, err := expandBackupPaths([]string{pattern})
		if err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("expected does not exist error, got: %v", err)
		}
	})

	t.Run("fails on invalid glob syntax", func(t *testing.T) {
		pattern := filepath.Join(base, "[unclosed")
		_, err := expandBackupPaths([]string{pattern})
		if err == nil || !strings.Contains(err.Error(), "invalid glob pattern") {
			t.Fatalf("expected invalid glob pattern error, got: %v", err)
		}
	})

	t.Run("fails on missing literal path", func(t *testing.T) {
		missing := filepath.Join(base, "no-such-file")
		_, err := expandBackupPaths([]string{missing})
		if err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("expected does not exist error, got: %v", err)
		}
	})
}
