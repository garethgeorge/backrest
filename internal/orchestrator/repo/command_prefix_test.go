package repo

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// TestResolveCommandPrefixIoniceUnavailable verifies that an io_nice setting does not
// fail when the ionice binary is missing (e.g. on macOS, which has no ionice). Repo
// creation must not be blocked by an IO priority that the platform cannot apply.
func TestResolveCommandPrefixIoniceUnavailable(t *testing.T) {
	// Cannot use t.Parallel() because t.Setenv is used.
	t.Setenv("PATH", t.TempDir()) // directory with no binaries, so ionice cannot be found

	prefix := &v1.CommandPrefix{
		IoNice: v1.CommandPrefix_IO_BEST_EFFORT_LOW,
	}
	if _, err := resolveCommandPrefix(prefix); err != nil {
		t.Fatalf("resolveCommandPrefix() error = %v, want nil when ionice is unavailable", err)
	}
}
