package oplog

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestQueryMatch_DeprecatedRepoID(t *testing.T) {
	t.Parallel()

	repoID := "repo-a"
	q := Query{DeprecatedRepoID: &repoID}

	if !q.Match(&v1.Operation{RepoId: "repo-a"}) {
		t.Fatal("expected Query.Match to match operation with same RepoId")
	}
	if q.Match(&v1.Operation{RepoId: "repo-b"}) {
		t.Fatal("expected Query.Match not to match operation with different RepoId")
	}
}
