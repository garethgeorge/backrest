package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

var engineID = strings.Repeat("a", 64)

func TestAssignRepoGUID(t *testing.T) {
	primary := &v1.Repo{Id: "a"}
	cfg := &v1.Config{Repos: []*v1.Repo{primary}}
	AssignRepoGUID(cfg, primary, engineID)
	if primary.Guid != engineID || primary.CloneOf != "" {
		t.Fatalf("first repo: guid=%q cloneOf=%q, want the repository ID and no cloneOf", primary.Guid, primary.CloneOf)
	}

	clone := &v1.Repo{Id: "b"}
	cfg.Repos = append(cfg.Repos, clone)
	AssignRepoGUID(cfg, clone, engineID)
	if clone.CloneOf != engineID || clone.Guid != CloneGUID(engineID, "b") || clone.Guid == engineID {
		t.Fatalf("copy: guid=%q cloneOf=%q", clone.Guid, clone.CloneOf)
	}
	if _, err := hex.DecodeString(clone.Guid); err != nil || len(clone.Guid) != 64 {
		t.Fatalf("derived guid %q isn't the 64-hex-char form validation requires", clone.Guid)
	}

	// Re-resolving either one (e.g. after a URI edit) keeps its role and guid.
	cloneGUID := clone.Guid
	AssignRepoGUID(cfg, clone, engineID)
	AssignRepoGUID(cfg, primary, engineID)
	if clone.Guid != cloneGUID || primary.Guid != engineID || primary.CloneOf != "" {
		t.Fatalf("re-resolve changed guids: primary=%q clone=%q", primary.Guid, clone.Guid)
	}

	// A third copy gets a guid distinct from both.
	third := &v1.Repo{Id: "c"}
	cfg.Repos = append(cfg.Repos, third)
	AssignRepoGUID(cfg, third, engineID)
	if third.Guid == engineID || third.Guid == cloneGUID || third.CloneOf != engineID {
		t.Fatalf("third copy: guid=%q cloneOf=%q", third.Guid, third.CloneOf)
	}

	// An unrelated repository is unaffected.
	other := &v1.Repo{Id: "d"}
	AssignRepoGUID(cfg, other, strings.Repeat("b", 64))
	if other.CloneOf != "" || other.Guid != strings.Repeat("b", 64) {
		t.Fatalf("unrelated repo: guid=%q cloneOf=%q", other.Guid, other.CloneOf)
	}
}

func TestSeparateClonedRepoGUIDs(t *testing.T) {
	// Placeholder guids from migration 004 (sha256 of the repo id) are left to guid discovery.
	sum := sha256.Sum256([]byte("legacy"))
	legacy := &v1.Repo{Id: "legacy", Guid: hex.EncodeToString(sum[:])}
	cfg := &v1.Config{Repos: []*v1.Repo{
		{Id: "a", Guid: engineID},
		{Id: "pending"},
		{Id: "b", Guid: engineID},
		{Id: "c", Guid: strings.Repeat("c", 64)},
		legacy,
	}}
	changed := SeparateClonedRepoGUIDs(cfg)
	if len(changed) != 1 || changed[0].Id != "b" || changed[0].Guid != engineID {
		t.Fatalf("changed = %v, want only b with its old guid", changed)
	}
	if b := FindRepo(cfg, "b"); b.Guid != CloneGUID(engineID, "b") || b.CloneOf != engineID {
		t.Fatalf("b: guid=%q cloneOf=%q", b.Guid, b.CloneOf)
	}
	if a := FindRepo(cfg, "a"); a.Guid != engineID || a.CloneOf != "" {
		t.Fatalf("a changed: %v", a)
	}
	if again := SeparateClonedRepoGUIDs(cfg); len(again) != 0 {
		t.Fatalf("second pass changed %v, want nothing", again)
	}
}
