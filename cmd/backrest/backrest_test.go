package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
)

func testOperation(msg string) *v1.Operation {
	return &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          "test-repo",
		RepoGuid:        "test-repo-guid",
		PlanId:          "test-plan",
		UnixTimeStartMs: 1_000,
		UnixTimeEndMs:   2_000,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		DisplayMessage:  msg,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
}

func queryAllOpMessages(t *testing.T, log *oplog.OpLog) []string {
	t.Helper()
	var msgs []string
	if err := log.Query(oplog.Query{}, func(op *v1.Operation) error {
		msgs = append(msgs, op.DisplayMessage)
		return nil
	}); err != nil {
		t.Fatalf("query oplog: %v", err)
	}
	return msgs
}

func TestOpenOpLog_MigrationFailureRecovery_RestoresValidBackup(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	// Step 1: Create initial valid DB with op1 and take a clean backup b1.
	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("initial openOpLog: %v", err)
	}
	if err := log1.Add(testOperation("op1")); err != nil {
		t.Fatalf("add op1: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	// Copy the healthy DB to a timestamped backup file containing op1.
	b1Path := fmt.Sprintf("%s-%s-s%02dm%02d.backup",
		oplogFile, time.Now().Add(time.Second).Format("20060102.150405.000"), 6, migrations.CurrentVersion)
	rawClean, err := os.ReadFile(oplogFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b1Path, rawClean, 0600); err != nil {
		t.Fatal(err)
	}

	// Step 2: Add op2 to main DB, rewind migration version to 5, and corrupt op2's protobuf blob
	// so NewSqliteStore + PRAGMA quick_check pass, but oplog.ApplyMigrations (migration 5) fails!
	log2, store2, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("second openOpLog: %v", err)
	}
	op2 := testOperation("op2")
	if err := log2.Add(op2); err != nil {
		t.Fatalf("add op2: %v", err)
	}
	if err := store2.SetVersion(oplog.CurrentVersion - 1); err != nil {
		t.Fatalf("rewind version: %v", err)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("close store2: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", oplogFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(context.Background(), "UPDATE operations SET operation = ? WHERE id = ?", []byte{0xff, 0xff, 0xff}, op2.Id); err != nil {
		_ = rawDB.Close()
		t.Fatalf("corrupt op2 blob: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Step 3: openOpLog must survive the migration failure, quarantine oplogFile, and restore b1.
	recoveredLog, recoveredStore, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("expected recovery after migration failure, got error: %v", err)
	}
	defer recoveredStore.Close()

	msgs := queryAllOpMessages(t, recoveredLog)
	if len(msgs) != 1 || msgs[0] != "op1" {
		t.Fatalf("expected [op1] restored from backup, got %v", msgs)
	}

	if q, _ := filepath.Glob(oplogFile + ".corrupt.*"); len(q) != 1 {
		t.Fatalf("expected corrupt oplogFile to be quarantined, got %v", q)
	}
}

func TestOpenOpLog_MigrationIOError_FallsBackToFreshDB(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	// Create existing DB with op1 so initial open triggers migration error on that existing op.
	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := log1.Add(testOperation("corrupt-op")); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// Remove any valid backups so recovery must fall back to a fresh DB.
	backups, _ := filepath.Glob(oplogFile + "-*.backup")
	for _, b := range backups {
		_ = os.Remove(b)
	}

	// Simulate issue #1174: migration 5 fails with sqlite3: disk I/O error whenever corrupt-op is present.
	applyWithIOErr := func(log *oplog.OpLog) error {
		var hasBadOp bool
		if err := log.Query(oplog.Query{}, func(op *v1.Operation) error {
			if op.DisplayMessage == "corrupt-op" {
				hasBadOp = true
			}
			return nil
		}); err != nil {
			return err
		}
		if hasBadOp {
			return fmt.Errorf("couldn't apply migration 5: transform: rows err: %w", sqlite3.IOERR)
		}
		return oplog.ApplyMigrations(log)
	}

	recoveredLog, recoveredStore, err := openOpLog(oplogFile, cfg, applyWithIOErr)
	if err != nil {
		t.Fatalf("expected fallback to fresh db, got error: %v", err)
	}
	defer recoveredStore.Close()

	if msgs := queryAllOpMessages(t, recoveredLog); len(msgs) != 0 {
		t.Fatalf("expected fresh empty oplog, got %v", msgs)
	}
	if q, _ := filepath.Glob(oplogFile + ".corrupt.*"); len(q) != 1 {
		t.Fatalf("expected quarantined oplogFile, got %v", q)
	}
}

func TestOpenOpLog_DowngradeError_DoesNotWipeDB(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := log1.Add(testOperation("future-op")); err != nil {
		t.Fatal(err)
	}
	if err := store1.SetVersion(oplog.CurrentVersion + 10); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	_, _, err = openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err == nil {
		t.Fatal("expected error for newer oplog spec version")
	}
	if sqlitestore.IsCorruptionError(err) {
		t.Fatalf("downgrade error must not be classified as corruption: %v", err)
	}
	if q, _ := filepath.Glob(filepath.Join(dir, "*.corrupt.*")); len(q) != 0 {
		t.Fatalf("downgrade error must not quarantine DB, got %v", q)
	}

	// Ensure lock was released and DB can still be opened without migration check.
	_, store2, err := openOpLog(oplogFile, cfg, nil)
	if err != nil {
		t.Fatalf("reopen without migrations: %v", err)
	}
	defer store2.Close()
}

func TestOpenOpLog_CorruptHeaderAndShm_RestoresBackup(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := log1.Add(testOperation("restored-op")); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// Replace empty initial backup with one containing restored-op.
	oldBackups, _ := filepath.Glob(oplogFile + "-*.backup")
	for _, b := range oldBackups {
		_ = os.Remove(b)
	}
	bPath := fmt.Sprintf("%s-%s-s%02dm%02d.backup",
		oplogFile, time.Now().Format("20060102.150405.000"), 6, migrations.CurrentVersion)
	rawClean, err := os.ReadFile(oplogFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, rawClean, 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate -shm renamed to oplog.sqlite.
	shmHeader := make([]byte, 32768)
	copy(shmHeader, []byte{0x18, 0x09, 0x22, 0x00, 0x01, 0x00, 0x00, 0x00})
	if err := os.WriteFile(oplogFile, shmHeader, 0600); err != nil {
		t.Fatal(err)
	}

	recoveredLog, recoveredStore, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("expected recovery from corrupt header, got: %v", err)
	}
	defer recoveredStore.Close()

	msgs := queryAllOpMessages(t, recoveredLog)
	if len(msgs) != 1 || msgs[0] != "restored-op" {
		t.Fatalf("expected [restored-op], got %v", msgs)
	}
	if q, _ := filepath.Glob(oplogFile + ".corrupt.*"); len(q) != 1 {
		t.Fatalf("expected 1 quarantined file, got %v", q)
	}
}
