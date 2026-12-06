package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/gofrs/flock"
	"github.com/ncruces/go-sqlite3"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func observeZapLogs() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zap.DebugLevel)
	return zap.New(core), logs
}

func makeBackupFromStore(t *testing.T, store *SqliteStore, dbPath string) string {
	t.Helper()
	if err := store.backup(dbPath, 20, true); err != nil {
		t.Fatalf("create backup: %v", err)
	}
	matches, err := listBackupFiles(dbPath, true)
	if err != nil || len(matches) == 0 {
		t.Fatalf("expected backup file, got %v (err=%v)", matches, err)
	}
	return matches[0] // listBackupFiles returns newest first when descending=true
}

func addTestOp(t *testing.T, store *SqliteStore, msg string) *v1.Operation {
	t.Helper()
	op := testutil.RandomOperation()
	op.Id = 0
	op.Modno = 0
	op.DisplayMessage = msg
	if err := store.Add(op); err != nil {
		t.Fatalf("add op %q: %v", msg, err)
	}
	return op
}

func TestIsCorruptionError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "ErrLocked", err: ErrLocked, want: false},
		{name: "ErrCorrupt", err: fmt.Errorf("check: %w", ErrCorrupt), want: true},
		{name: "CORRUPT", err: fmt.Errorf("wrap: %w", sqlite3.CORRUPT), want: true},
		{name: "CORRUPT_INDEX", err: fmt.Errorf("wrap: %w", sqlite3.CORRUPT_INDEX), want: true},
		{name: "NOTADB", err: fmt.Errorf("wrap: %w", sqlite3.NOTADB), want: true},
		{name: "IOERR", err: fmt.Errorf("wrap: %w", sqlite3.IOERR), want: false},
		{name: "IOERR_SHORT_READ", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_SHORT_READ), want: false},
		{name: "IOERR_READ", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_READ), want: false},
		{name: "IOERR_DATA", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_DATA), want: false},
		{name: "IOERR_CORRUPTFS", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_CORRUPTFS), want: false},
		{name: "IOERR_IN_PAGE", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_IN_PAGE), want: false},
		{name: "IOERR_WRITE", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_WRITE), want: false},
		{name: "IOERR_FSYNC", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_FSYNC), want: false},
		{name: "IOERR_DIR_FSYNC", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_DIR_FSYNC), want: false},
		{name: "IOERR_DELETE", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_DELETE), want: false},
		{name: "IOERR_TRUNCATE", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_TRUNCATE), want: false},
		{name: "IOERR_SHMOPEN", err: fmt.Errorf("wrap: %w", sqlite3.IOERR_SHMOPEN), want: false},
		{name: "os.ErrPermission", err: fmt.Errorf("open: %w", os.ErrPermission), want: false},
		{name: "EACCES", err: fmt.Errorf("open: %w", syscall.EACCES), want: false},
		{name: "EPERM", err: fmt.Errorf("open: %w", syscall.EPERM), want: false},
		{name: "ENOSPC", err: fmt.Errorf("write: %w", syscall.ENOSPC), want: false},
		{name: "EROFS", err: fmt.Errorf("write: %w", syscall.EROFS), want: false},
		{name: "PERM", err: sqlite3.PERM, want: false},
		{name: "BUSY", err: sqlite3.BUSY, want: false},
		{name: "LOCKED", err: sqlite3.LOCKED, want: false},
		{name: "READONLY", err: sqlite3.READONLY, want: false},
		{name: "FULL", err: sqlite3.FULL, want: false},
		{name: "NOMEM", err: sqlite3.NOMEM, want: false},
		{name: "CANTOPEN", err: sqlite3.CANTOPEN, want: false},
		{name: "IOERR_ACCESS", err: sqlite3.IOERR_ACCESS, want: false},
		{name: "IOERR_LOCK", err: sqlite3.IOERR_LOCK, want: false},
		{name: "IOERR_RDLOCK", err: sqlite3.IOERR_RDLOCK, want: false},
		{name: "IOERR_UNLOCK", err: sqlite3.IOERR_UNLOCK, want: false},
		{name: "IOERR_SHMLOCK", err: sqlite3.IOERR_SHMLOCK, want: false},
		{name: "IOERR_BLOCKED", err: sqlite3.IOERR_BLOCKED, want: false},
		{name: "IOERR_NOMEM", err: sqlite3.IOERR_NOMEM, want: false},
		{name: "string malformed", err: errors.New("getting database schema version: sqlite3: database disk image is malformed"), want: true},
		{name: "string notadb", err: errors.New("run multiline query: sqlite3: file is not a database"), want: true},
		{name: "string ioerr", err: errors.New("transform: rows err: sqlite3: disk I/O error"), want: false},
		{name: "string downgrade", err: errors.New("oplog spec 99 is greater than the latest known spec 6"), want: false},
		{name: "string locked", err: errors.New("sqlite db is locked"), want: false},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsCorruptionError(tc.err); got != tc.want {
				t.Errorf("IsCorruptionError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestRecovery_CorruptMainDB_WithoutBackup_StartsFresh(t *testing.T) {
	t.Parallel()
	logger, logs := observeZapLogs()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	corruptData := []byte("this is definitely not a sqlite database file")
	corruptWal := []byte("corrupt wal sidecar")
	corruptShm := []byte("corrupt shm sidecar")
	if err := os.WriteFile(dbPath, corruptData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-wal", corruptWal, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-shm", corruptShm, 0600); err != nil {
		t.Fatal(err)
	}

	store, err := openSqliteStoreWithMigration(dbPath, nil, logger)
	if err != nil {
		t.Fatalf("expected graceful recovery, got error: %v", err)
	}

	// Verify quarantined files exist with original contents preserved.
	qMain, _ := filepath.Glob(filepath.Join(dir, "oplog.sqlite.corrupt.*"))
	qWal, _ := filepath.Glob(filepath.Join(dir, "oplog.sqlite-wal.corrupt.*"))
	qShm, _ := filepath.Glob(filepath.Join(dir, "oplog.sqlite-shm.corrupt.*"))
	if len(qMain) != 1 || len(qWal) != 1 || len(qShm) != 1 {
		t.Fatalf("expected 1 quarantined file each for main/wal/shm, got main=%v wal=%v shm=%v", qMain, qWal, qShm)
	}
	if got, err := os.ReadFile(qMain[0]); err != nil || string(got) != string(corruptData) {
		t.Fatalf("quarantined main file content mismatch: got=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(qWal[0]); err != nil || string(got) != string(corruptWal) {
		t.Fatalf("quarantined wal file content mismatch: got=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(qShm[0]); err != nil || string(got) != string(corruptShm) {
		t.Fatalf("quarantined shm file content mismatch: got=%q err=%v", got, err)
	}

	// Store should be completely functional.
	addTestOp(t, store, "fresh-op")
	ops := queryAllOperations(t, store)
	if len(ops) != 1 || ops[0].DisplayMessage != "fresh-op" {
		t.Fatalf("expected 1 fresh op, got %v", ops)
	}

	// Verify warning log mentions quarantine, fresh init, and safe repo backups.
	foundFreshWarn := false
	for _, entry := range logs.FilterLevelExact(zap.WarnLevel).All() {
		if strings.Contains(entry.Message, "fresh sqlite operation log") &&
			strings.Contains(entry.Message, "restic repositories are safe") {
			foundFreshWarn = true
		}
	}
	if !foundFreshWarn {
		t.Errorf("expected actionable fresh recovery warning log, got logs: %+v", logs.All())
	}

	if err := store.Close(); err != nil {
		t.Fatalf("close recovered store: %v", err)
	}

	// Verify lock was cleanly released and DB reopens normally.
	store2, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("reopen fresh store: %v", err)
	}
	defer store2.Close()
}

func TestRecovery_ShmRenamedToMainDB_WithWalSidecar_RestoresBackup(t *testing.T) {
	t.Parallel()
	logger, logs := observeZapLogs()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	addTestOp(t, store, "preserved-op-1")
	addTestOp(t, store, "preserved-op-2")
	backupPath := makeBackupFromStore(t, store, dbPath)

	// Capture real -shm bytes while the store is open (reproducing issue #1174 step 6).
	shmBytes, err := os.ReadFile(dbPath + "-shm")
	if err != nil || len(shmBytes) == 0 {
		// Fallback simulated SHM header if platform didn't materialize -shm
		shmBytes = make([]byte, 32768)
		copy(shmBytes, []byte{0x18, 0x09, 0x22, 0x00, 0x01, 0x00, 0x00, 0x00})
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Reproduce #1174: replace oplog.sqlite with oplog.sqlite-shm and leave a corrupt -wal.
	if err := os.WriteFile(dbPath, shmBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-wal", []byte("stale wal bytes"), 0600); err != nil {
		t.Fatal(err)
	}

	recovered, err := openSqliteStoreWithMigration(dbPath, nil, logger)
	if err != nil {
		t.Fatalf("expected recovery from backup, got error: %v", err)
	}
	defer recovered.Close()

	ops := queryAllOperations(t, recovered)
	if len(ops) != 2 || ops[0].DisplayMessage != "preserved-op-1" || ops[1].DisplayMessage != "preserved-op-2" {
		t.Fatalf("expected 2 restored operations, got %v", ops)
	}

	qMain, _ := filepath.Glob(filepath.Join(dir, "oplog.sqlite.corrupt.*"))
	qWal, _ := filepath.Glob(filepath.Join(dir, "oplog.sqlite-wal.corrupt.*"))
	if len(qMain) != 1 || len(qWal) != 1 {
		t.Fatalf("expected quarantined main and wal files, got main=%v wal=%v", qMain, qWal)
	}

	foundRestoreWarn := false
	for _, entry := range logs.FilterLevelExact(zap.WarnLevel).All() {
		if strings.Contains(entry.Message, "recovered sqlite operation log from backup") &&
			entry.ContextMap()["restored_backup"] == backupPath {
			foundRestoreWarn = true
		}
	}
	if !foundRestoreWarn {
		t.Errorf("expected warning naming restored backup %q, got logs: %+v", backupPath, logs.All())
	}
}

func TestRecovery_CorruptTablePage_CaughtByQuickCheck_RestoresBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	for i := 0; i < 40; i++ {
		addTestOp(t, store, fmt.Sprintf("op-%02d", i))
	}
	makeBackupFromStore(t, store, dbPath)
	// Checkpoint WAL into main DB file so the pages on disk are populated.
	if _, err := store.dbpool.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Corrupt the last 4KB page while leaving the 100-byte SQLite header completely intact.
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 8192 {
		t.Fatalf("expected multi-page db, got %d bytes", len(raw))
	}
	for i := len(raw) - 4096; i < len(raw); i++ {
		raw[i] = 0xFF
	}
	if err := os.WriteFile(dbPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	recovered, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("expected recovery after page corruption, got error: %v", err)
	}
	defer recovered.Close()

	ops := queryAllOperations(t, recovered)
	if len(ops) != 40 {
		t.Fatalf("expected 40 restored operations, got %d", len(ops))
	}
	qMain, _ := filepath.Glob(filepath.Join(dir, "oplog.sqlite.corrupt.*"))
	if len(qMain) != 1 {
		t.Fatalf("expected 1 quarantined main db, got %v", qMain)
	}
}

func TestRecovery_SkipsCorruptBackups_FallsBackToOlderGoodBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	addTestOp(t, store, "good-op")
	b1 := makeBackupFromStore(t, store, dbPath)

	addTestOp(t, store, "later-op")
	b2 := makeBackupFromStore(t, store, dbPath)
	b3 := makeBackupFromStore(t, store, dbPath)
	b4 := makeBackupFromStore(t, store, dbPath)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Remove the initial empty backup created by NewSqliteStore so only b1..b4 remain.
	allBackups, _ := listBackupFiles(dbPath, true)
	for _, b := range allBackups {
		if b != b1 && b != b2 && b != b3 && b != b4 {
			_ = os.Remove(b)
		}
	}

	// Corrupt main db and newer backups b4 (0 bytes), b3 (non-SQLite), b2 (valid header, corrupt page).
	if err := os.WriteFile(dbPath, []byte("corrupt main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b4, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b3, []byte("not sqlite"), 0600); err != nil {
		t.Fatal(err)
	}
	b2Bytes, err := os.ReadFile(b2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 4096; i < len(b2Bytes) && i < 8192; i++ {
		b2Bytes[i] = 0xFF
	}
	if err := os.WriteFile(b2, b2Bytes, 0600); err != nil {
		t.Fatal(err)
	}

	recovered, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("expected fallback to older good backup %q, got error: %v", b1, err)
	}
	defer recovered.Close()

	ops := queryAllOperations(t, recovered)
	if len(ops) != 1 || ops[0].DisplayMessage != "good-op" {
		t.Fatalf("expected 1 op from b1 (%q), got %v", b1, ops)
	}

	// Broken backups b2/b3/b4 should have been quarantined so they don't block future backups.
	for _, broken := range []string{b2, b3, b4} {
		if _, err := os.Stat(broken); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected broken backup %q to be quarantined", broken)
		}
		q, _ := filepath.Glob(broken + ".corrupt.*")
		if len(q) != 1 {
			t.Errorf("expected quarantined copy of %q, got %v", broken, q)
		}
	}
}

func TestRecovery_AllBackupsCorrupt_FallsBackToFreshDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	addTestOp(t, store, "op-before-total-corruption")
	b1 := makeBackupFromStore(t, store, dbPath)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Corrupt main db and all existing backups.
	if err := os.WriteFile(dbPath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	backups, _ := listBackupFiles(dbPath, true)
	for _, b := range backups {
		if err := os.WriteFile(b, []byte("corrupt backup"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	recovered, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("expected fresh db recovery, got error: %v", err)
	}
	defer recovered.Close()

	if q, _ := filepath.Glob(b1 + ".corrupt.*"); len(q) != 1 {
		t.Errorf("expected corrupt backup %q to be quarantined, got %v", b1, q)
	}

	ops := queryAllOperations(t, recovered)
	if len(ops) != 0 {
		t.Fatalf("expected empty fresh db, got %d ops", len(ops))
	}
	addTestOp(t, recovered, "new-op-after-recovery")
	if got := queryAllOperations(t, recovered); len(got) != 1 {
		t.Fatalf("expected 1 op added after fresh recovery, got %d", len(got))
	}
}

func TestRecovery_TruncatedZeroByteDB_WithBackup_RestoresBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	addTestOp(t, store, "surviving-op")
	makeBackupFromStore(t, store, dbPath)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate truncation to 0 bytes.
	if err := os.WriteFile(dbPath, nil, 0600); err != nil {
		t.Fatal(err)
	}

	recovered, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("expected recovery from truncated 0-byte db, got error: %v", err)
	}
	defer recovered.Close()

	ops := queryAllOperations(t, recovered)
	if len(ops) != 1 || ops[0].DisplayMessage != "surviving-op" {
		t.Fatalf("expected surviving-op restored, got %v", ops)
	}
}

func TestNewSqliteStore_ErrLocked_DoesNotTouchOrQuarantine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	sentinelBytes := []byte("corrupt bytes that must not be touched while locked")
	if err := os.WriteFile(dbPath, sentinelBytes, 0600); err != nil {
		t.Fatal(err)
	}

	lock := flock.New(dbPath + ".lock")
	locked, err := lock.TryLock()
	if err != nil || !locked {
		t.Fatalf("failed to acquire test lock: locked=%v err=%v", locked, err)
	}
	defer lock.Unlock()

	_, err = NewSqliteStore(dbPath)
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}

	// Verify file was not modified or quarantined.
	got, readErr := os.ReadFile(dbPath)
	if readErr != nil || string(got) != string(sentinelBytes) {
		t.Fatalf("locked db file was modified: got=%q err=%v", got, readErr)
	}
	if q, _ := filepath.Glob(filepath.Join(dir, "*.corrupt.*")); len(q) != 0 {
		t.Fatalf("expected no quarantined files on ErrLocked, got %v", q)
	}
}

func TestNewSqliteStore_PermissionDenied_DoesNotQuarantine_NoLockLeak(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping chmod permission test on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("skipping permission denied test when running as root")
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	addTestOp(t, store, "protected-op")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dbPath, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dbPath, 0600) })

	if _, err := NewSqliteStore(dbPath); err == nil {
		t.Fatal("expected error opening chmod 0000 db")
	} else if errors.Is(err, ErrLocked) {
		t.Fatalf("expected permission error, got ErrLocked")
	}

	// Verify file was NOT quarantined.
	if q, _ := filepath.Glob(filepath.Join(dir, "*.corrupt.*")); len(q) != 0 {
		t.Fatalf("expected no quarantined files on permission error, got %v", q)
	}

	// Restore permissions and ensure lock was NOT leaked.
	if err := os.Chmod(dbPath, 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatalf("expected reopen to succeed without leaked lock, got: %v", err)
	}
	defer reopened.Close()

	ops := queryAllOperations(t, reopened)
	if len(ops) != 1 || ops[0].DisplayMessage != "protected-op" {
		t.Fatalf("expected protected-op preserved, got %v", ops)
	}
}

func TestOpenSqliteStoreWithMigration_PostOpenErrorPaths(t *testing.T) {
	t.Run("non-corruption postOpen error preserves db and unlocks", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oplog.sqlite")

		store, err := NewSqliteStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		addTestOp(t, store, "existing-op")
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		nonCorruptErr := errors.New("oplog spec 99 is greater than the latest known spec 6")
		_, err = OpenSqliteStoreWithMigration(dbPath, func(s *SqliteStore) error {
			return nonCorruptErr
		})
		if !errors.Is(err, nonCorruptErr) {
			t.Fatalf("expected %v, got %v", nonCorruptErr, err)
		}
		if q, _ := filepath.Glob(filepath.Join(dir, "*.corrupt.*")); len(q) != 0 {
			t.Fatalf("expected no quarantined files on non-corruption error, got %v", q)
		}

		// Lock must be released cleanly.
		reopened, err := NewSqliteStore(dbPath)
		if err != nil {
			t.Fatalf("reopen after non-corruption error: %v", err)
		}
		defer reopened.Close()
		if ops := queryAllOperations(t, reopened); len(ops) != 1 || ops[0].DisplayMessage != "existing-op" {
			t.Fatalf("expected existing-op preserved, got %v", ops)
		}
	})

	t.Run("corruption in postOpen quarantines and falls back to passing backup", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oplog.sqlite")

		store, err := NewSqliteStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		addTestOp(t, store, "op1")
		_ = makeBackupFromStore(t, store, dbPath)

		addTestOp(t, store, "op2")
		b2 := makeBackupFromStore(t, store, dbPath)
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		// Simulate migration/postOpen failing with sqlite3.CORRUPT whenever op2 is present
		// (causing both main db and b2 to fail migration, falling back to b1).
		recovered, err := OpenSqliteStoreWithMigration(dbPath, func(s *SqliteStore) error {
			var hasOp2 bool
			if err := s.Query(oplog.Query{}, func(op *v1.Operation) error {
				if op.DisplayMessage == "op2" {
					hasOp2 = true
				}
				return nil
			}); err != nil {
				return err
			}
			if hasOp2 {
				return fmt.Errorf("transform: rows err: %w", sqlite3.CORRUPT)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("expected postOpen corruption recovery, got: %v", err)
		}
		defer recovered.Close()

		ops := queryAllOperations(t, recovered)
		if len(ops) != 1 || ops[0].DisplayMessage != "op1" {
			t.Fatalf("expected fallback to b1 with op1, got %v", ops)
		}

		if q, _ := filepath.Glob(b2 + ".corrupt.*"); len(q) != 1 {
			t.Fatalf("expected failing backup b2 %q to be quarantined, got %v", b2, q)
		}
	})

	t.Run("ioerr fails fast without quarantining db", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "oplog.sqlite")

		store, err := NewSqliteStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		addTestOp(t, store, "healthy-op")
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		ioErr := fmt.Errorf("read rows: %w", sqlite3.IOERR_READ)
		_, err = OpenSqliteStoreWithMigration(dbPath, func(s *SqliteStore) error {
			return ioErr
		})
		if !errors.Is(err, ioErr) {
			t.Fatalf("expected %v, got %v", ioErr, err)
		}
		if !strings.Contains(err.Error(), "database left untouched") {
			t.Fatalf("expected fail-fast actionable context in error, got: %v", err)
		}
		if q, _ := filepath.Glob(filepath.Join(dir, "*.corrupt.*")); len(q) != 0 {
			t.Fatalf("expected no quarantined files on IOERR, got %v", q)
		}

		reopened, err := NewSqliteStore(dbPath)
		if err != nil {
			t.Fatalf("reopen after IOERR: %v", err)
		}
		defer reopened.Close()
		if ops := queryAllOperations(t, reopened); len(ops) != 1 || ops[0].DisplayMessage != "healthy-op" {
			t.Fatalf("expected healthy-op preserved, got %v", ops)
		}
	})
}

func TestSqliteStore_Close_ReleasesLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	lock := flock.New(dbPath + ".lock")
	locked, err := lock.TryLock()
	if err != nil || !locked {
		t.Fatalf("expected lock to be released after Close(), got locked=%v err=%v", locked, err)
	}
	_ = lock.Unlock()
}

func TestUniquePathHelpers_ReturnErrorOnStatFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Using a regular file as a parent directory causes os.Stat on child paths to
	// fail with ENOTDIR (non-ErrNotExist), which must return immediately rather than spinning.
	notADir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := uniqueCorruptTimestamp([]string{filepath.Join(notADir, "oplog.sqlite")}); err == nil {
		t.Fatal("expected error from uniqueCorruptTimestamp on non-directory parent")
	}

	store, err := NewSqliteStore(filepath.Join(dir, "ok.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, _, err := store.prepareBackup(filepath.Join(notADir, "ok.sqlite"), 3, true); err == nil {
		t.Fatal("expected error from prepareBackup on non-directory parent")
	}
}

func TestRestoreFromBackups_PermissionErrorDoesNotQuarantineBackup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping chmod permission test on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("skipping permission denied test when running as root")
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	b1 := makeBackupFromStore(t, store, dbPath)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(dbPath, []byte("corrupt main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(b1, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(b1, 0600) })

	if _, err := NewSqliteStore(dbPath); err == nil {
		t.Fatal("expected error when backup header cannot be read due to permission error")
	}
	if _, err := os.Stat(b1); err != nil {
		t.Fatalf("expected unreadable backup %q to remain untouched, got stat err: %v", b1, err)
	}
	if q, _ := filepath.Glob(b1 + ".corrupt.*"); len(q) != 0 {
		t.Fatalf("expected unreadable backup %q not to be quarantined, got %v", b1, q)
	}
}

func TestOpenSqliteStoreWithMigration_PeriodicBackupIncludesPostOpenMigrations(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oplog.sqlite")

	// Initial open creates DB + initial backup; remove backups and simulate a pre-migration state.
	store, err := NewSqliteStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	existingBackups, _ := listBackupFiles(dbPath, false)
	for _, b := range existingBackups {
		_ = os.Remove(b)
	}

	// Reopen with a postOpen migration that writes an operation; backup must run AFTER postOpen
	// so the backup captures the post-migration state and uses oplog.CurrentVersion in its suffix.
	migratedStore, err := OpenSqliteStoreWithMigration(dbPath, func(s *SqliteStore) error {
		addTestOp(t, s, "post-migration-op")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := migratedStore.Close(); err != nil {
		t.Fatal(err)
	}

	backups, err := listBackupFiles(dbPath, true)
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup after migration, got %v (err=%v)", backups, err)
	}
	wantSuffix := fmt.Sprintf("s%02dm%02d.backup", sqlSchemaVersion, oplog.CurrentVersion)
	if !strings.HasSuffix(backups[0], wantSuffix) {
		t.Fatalf("expected backup %q to end with %q", backups[0], wantSuffix)
	}

	// Open the backup directly to prove it already includes post-migration-op.
	backupStore, err := NewSqliteStore(backups[0])
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer backupStore.Close()
	ops := queryAllOperations(t, backupStore)
	if len(ops) != 1 || ops[0].DisplayMessage != "post-migration-op" {
		t.Fatalf("expected post-migration-op inside backup, got %v", ops)
	}
}
