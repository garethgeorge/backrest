package sqlitestore

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/ncruces/go-sqlite3/vfs"
)

// TestBackup_NewDatabaseCreatesValidBackup verifies that a new database creates
// a backup during initialization and that the backup is valid and can be read.
func TestBackup_NewDatabaseCreatesValidBackup(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "test.db")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer store.Close()

	// NewSqliteStore should have created an initial backup
	matches, err := filepath.Glob(filepath.Join(tempDir, "test.db-*.backup"))
	if err != nil {
		t.Fatalf("failed to glob for backups: %v", err)
	}

	if len(matches) != 1 {
		t.Fatalf("expected 1 backup file from NewSqliteStore, got %d", len(matches))
	}

	// Verify the backup file exists and is not empty
	info, err := os.Stat(matches[0])
	if err != nil {
		t.Fatalf("failed to stat backup file: %v", err)
	}

	if info.Size() == 0 {
		t.Fatal("backup file is empty")
	}

	// Try to open the backup as a SQLite database to verify it's valid
	backupStore, err := NewSqliteStore(matches[0])
	if err != nil {
		t.Fatalf("backup file is not a valid SQLite database: %v", err)
	}
	defer backupStore.Close()
}

// TestBackup_CleansUpOldBackups verifies that after running backup multiple times,
// it correctly cleans up old backups and keeps only the specified number.
func TestBackup_CleansUpOldBackups(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "test.db")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer store.Close()

	// Clear the initial backup created during NewSqliteStore
	matches, _ := filepath.Glob(filepath.Join(tempDir, "test.db-*.bak"))
	for _, match := range matches {
		os.Remove(match)
	}

	// Create 10 backups with force=true, keeping only 3
	for i := 0; i < 10; i++ {
		time.Sleep(10 * time.Millisecond) // Ensure different timestamps
		err = store.backup(dbPath, 3, true)
		if err != nil {
			t.Fatalf("failed to run backup %d: %v", i, err)
		}
	}

	// Should have only 3 backups remaining
	matches, err = filepath.Glob(filepath.Join(tempDir, "test.db-*.backup"))
	if err != nil {
		t.Fatalf("failed to glob for backups: %v", err)
	}

	if len(matches) != 3 {
		t.Errorf("expected 3 backups (keepCount=3), got %d", len(matches))
	}
}

func TestOgidCacheNotPoisonedOnRollback(t *testing.T) {
	store, _ := NewMemorySqliteStore(t)
	defer store.Close()
	mk := func(r, msg string) *v1.Operation {
		return &v1.Operation{InstanceId: "i", RepoId: r, RepoGuid: "g-" + r, PlanId: "p-" + r, UnixTimeStartMs: 1000, DisplayMessage: msg, Op: &v1.Operation_OperationBackup{}}
	}
	count := func(repo string) (n int) {
		if err := store.Query(oplog.Query{}.SetRepoID(repo), func(*v1.Operation) error { n++; return nil }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ghost := mk("r1", "ghost")
	ghost.Id, ghost.FlowId = 9999, 9999
	if err := store.Update(ghost); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("Update(ghost) = %v, want ErrNotExist", err)
	}
	if err := store.Add(mk("r2", "a"), mk("r1", "b"), mk("r2", "c")); err != nil || count("r1") != 1 || count("r2") != 2 {
		t.Fatalf("after Add: err=%v r1=%d r2=%d", err, count("r1"), count("r2"))
	}
	if err := store.Transform(oplog.Query{}.SetRepoID("r2"), func(op *v1.Operation) (*v1.Operation, error) {
		if op.DisplayMessage == "a" {
			op.RepoId, op.RepoGuid = "r3", "g-r3"
			return op, nil
		}
		return &v1.Operation{Id: op.Id}, nil
	}); err == nil {
		t.Fatal("expected Transform validation error")
	}
	if err := store.Add(mk("r4", "d"), mk("r3", "e")); err != nil || count("r3") != 1 || count("r4") != 1 {
		t.Fatalf("after Transform rollback: err=%v r3=%d r4=%d", err, count("r3"), count("r4"))
	}
}

func TestSqliteStorePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions")
	}
	dbPath := filepath.Join(t.TempDir(), "oplog.sqlite")
	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	required := []string{dbPath}
	if vfs.SupportsSharedMemory {
		required = append(required, dbPath+"-wal", dbPath+"-shm")
	}
	for _, p := range required {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, err=%v, want 600", p, info, err)
		}
	}
	backups, err := listBackupFiles(dbPath, false)
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups=%v err=%v", backups, err)
	}
	if info, err := os.Stat(backups[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("backup %s mode = %v, err=%v, want 600", backups[0], info, err)
	}
}
