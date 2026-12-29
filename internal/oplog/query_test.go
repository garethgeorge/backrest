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

func TestQueryMatch_RepoID(t *testing.T) {
	t.Parallel()

	q := Query{}.SetRepoID("repo-a")
	if !q.Match(&v1.Operation{RepoId: "repo-a"}) {
		t.Fatal("expected SetRepoID query to match operation with same RepoId")
	}
	if q.Match(&v1.Operation{RepoId: "repo-b"}) {
		t.Fatal("expected SetRepoID query not to match operation with different RepoId")
	}

	pendingQuery := Query{}.SetRepoGUID("").SetRepoID("repo-a")
	if !pendingQuery.Match(&v1.Operation{RepoGuid: "", RepoId: "repo-a"}) {
		t.Fatal("expected pending query to match empty-GUID operation for repo-a")
	}
	if pendingQuery.Match(&v1.Operation{RepoGuid: "", RepoId: "repo-b"}) {
		t.Fatal("expected pending query not to match empty-GUID operation for repo-b")
	}
	if pendingQuery.Match(&v1.Operation{RepoGuid: "guid-a", RepoId: "repo-a"}) {
		t.Fatal("expected pending query not to match active-GUID operation for repo-a")
	}
}
