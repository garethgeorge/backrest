package api

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/test/helpers"
)

// Two drives that are byte-for-byte copies of one repository, then backed up separately so each
// has a snapshot the other lacks — the setup that made the copies share one snapshot index.
func newDivergedClones(t *testing.T) (dirA, dirB string, onlyA, onlyB string) {
	t.Helper()
	ctx := context.Background()
	bin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	dirA, dirB = filepath.Join(tmp, "a"), filepath.Join(tmp, "b")
	src := helpers.CreateTestData(t)
	open := func(dir string) *restic.Repo {
		return restic.NewRepo(bin, dir, restic.WithFlags("--no-cache"), restic.WithEnv("RESTIC_PASSWORD=pw"))
	}
	if err := open(dirA).Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := open(dirA).Backup(ctx, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dirB, os.DirFS(dirA)); err != nil {
		t.Fatal(err)
	}
	backup := func(dir string) string {
		if err := os.WriteFile(filepath.Join(src, "changed"), []byte(dir), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := open(dir).Backup(ctx, []string{src}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s.SnapshotId
	}
	return dirA, dirB, backup(dirA), backup(dirB)
}

// indexedSnapshots runs an index task for repoID and returns the snapshot IDs Backrest then
// tracks (not forgotten) under that repo's guid.
func indexedSnapshots(t *testing.T, sut systemUnderTest, repoID string) []string {
	t.Helper()
	r, err := sut.orch.GetRepo(repoID)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sut.orch.CreateUnscheduledTask(tasks.NewOneoffIndexSnapshotsTask(r, time.Now()), tasks.TaskPriorityDefault, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := sut.orch.RunTask(context.Background(), st); err != nil {
		t.Fatalf("index %s: %v", repoID, err)
	}
	return trackedSnapshots(t, sut.oplog, r.Guid)
}

func trackedSnapshots(t *testing.T, log *oplog.OpLog, guid string) []string {
	t.Helper()
	var ids []string
	if err := log.Query(oplog.Query{}.SetRepoGUID(guid), func(op *v1.Operation) error {
		if idx := op.GetOperationIndexSnapshot(); idx != nil && !idx.Forgot {
			ids = append(ids, idx.Snapshot.Id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestAddRepo_ClonedRepositoryKeepsSeparateHistory(t *testing.T) {
	t.Parallel()
	dirA, dirB, onlyA, onlyB := newDivergedClones(t)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{Modno: 1, Instance: "test"}))
	ctx := context.Background()

	for _, r := range []*v1.Repo{{Id: "drive-a", Uri: dirA, Password: "pw", Flags: []string{"--no-cache"}}, {Id: "drive-b", Uri: dirB, Password: "pw", Flags: []string{"--no-cache"}}} {
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: r})); err != nil {
			t.Fatalf("AddRepo(%s): %v", r.Id, err)
		}
	}
	a, _ := sut.orch.GetRepo("drive-a")
	b, _ := sut.orch.GetRepo("drive-b")
	if a.CloneOf != "" || b.CloneOf != a.Guid || b.Guid == a.Guid {
		t.Fatalf("a: guid=%s cloneOf=%q; b: guid=%s cloneOf=%q — want b flagged as a clone of a with its own guid", a.Guid, a.CloneOf, b.Guid, b.CloneOf)
	}

	indexedSnapshots(t, sut, "drive-a")
	gotB := indexedSnapshots(t, sut, "drive-b")
	// Indexing B must not mark A's own snapshot forgotten, and vice versa.
	gotA := trackedSnapshots(t, sut.oplog, a.Guid)
	if len(gotA) != 2 || !slices.Contains(gotA, onlyA) || slices.Contains(gotA, onlyB) {
		t.Errorf("drive-a tracks %v, want its 2 snapshots incl. %s and not %s", gotA, onlyA, onlyB)
	}
	if len(gotB) != 2 || !slices.Contains(gotB, onlyB) || slices.Contains(gotB, onlyA) {
		t.Errorf("drive-b tracks %v, want its 2 snapshots incl. %s and not %s", gotB, onlyB, onlyA)
	}

	// Moving the clone to another path that holds the same repository is still allowed.
	b.Uri = dirA
	if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: b})); err != nil {
		t.Fatalf("re-pointing clone at a copy of the same repository: %v", err)
	}
	if b2, _ := sut.orch.GetRepo("drive-b"); b2.Guid != b.Guid || b2.CloneOf != a.Guid {
		t.Fatalf("clone guid changed on URI edit: %s → %s", b.Guid, b2.Guid)
	}
}

func TestSeparateClonedRepos_ExistingDuplicateGUIDs(t *testing.T) {
	t.Parallel()
	dirA, dirB, onlyA, onlyB := newDivergedClones(t)
	// A config from before clone detection: both copies were discovered with the same guid.
	cfgMgr := createConfigManager(&v1.Config{Modno: 1, Instance: "test"})
	sut := createSystemUnderTest(t, cfgMgr)
	ctx := context.Background()
	for _, r := range []*v1.Repo{{Id: "drive-a", Uri: dirA, Password: "pw", Flags: []string{"--no-cache"}}, {Id: "drive-b", Uri: dirB, Password: "pw", Flags: []string{"--no-cache"}}} {
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: r})); err != nil {
			t.Fatal(err)
		}
	}
	shared := ""
	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		b := config.FindRepo(c, "drive-b")
		shared = b.CloneOf
		b.Guid, b.CloneOf = b.CloneOf, ""
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := sut.orch.RefreshConfig(); err != nil {
		t.Fatal(err)
	}
	indexedSnapshots(t, sut, "drive-b") // B's history recorded under the shared guid

	if err := sut.orch.SeparateClonedRepos(); err != nil {
		t.Fatalf("SeparateClonedRepos: %v", err)
	}
	b, _ := sut.orch.GetRepo("drive-b")
	if b.CloneOf != shared || b.Guid != config.CloneGUID(shared, "drive-b") {
		t.Fatalf("drive-b: guid=%s cloneOf=%q", b.Guid, b.CloneOf)
	}
	// B's existing history moved with it.
	if got := trackedSnapshots(t, sut.oplog, b.Guid); !slices.Contains(got, onlyB) {
		t.Errorf("drive-b's history wasn't moved to its new guid: %v", got)
	}
	if gotA := indexedSnapshots(t, sut, "drive-a"); !slices.Contains(gotA, onlyA) || slices.Contains(gotA, onlyB) {
		t.Errorf("drive-a tracks %v after separation", gotA)
	}
	if gotB := trackedSnapshots(t, sut.oplog, b.Guid); !slices.Contains(gotB, onlyB) {
		t.Errorf("indexing drive-a forgot drive-b's snapshot: %v", gotB)
	}
	// Running it again is a no-op.
	if err := sut.orch.SeparateClonedRepos(); err != nil {
		t.Fatal(err)
	}
	if b2, _ := sut.orch.GetRepo("drive-b"); b2.Guid != b.Guid {
		t.Fatalf("second run changed guid")
	}
}
