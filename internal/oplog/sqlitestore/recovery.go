package sqlitestore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/garethgeorge/backrest/internal/kvstore"
	"github.com/gofrs/flock"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/vfs"
	"go.uber.org/zap"
)

// IsCorruptionError reports whether err indicates SQLite database corruption
// (SQLITE_CORRUPT, SQLITE_NOTADB, ErrCorrupt, or failed PRAGMA quick_check).
// Operational/I/O errors (including SQLITE_IOERR*), lock contention, permission
// errors, and disk-full errors return false so transient mount or storage issues
// fail fast without quarantining healthy databases.
func IsCorruptionError(err error) bool {
	if err == nil {
		return false
	}

	if errors.Is(err, ErrLocked) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.EDQUOT) {
		return false
	}

	if errors.Is(err, ErrCorrupt) {
		return true
	}

	var extCode sqlite3.ExtendedErrorCode
	if errors.As(err, &extCode) {
		switch extCode.Code() {
		case sqlite3.CORRUPT, sqlite3.NOTADB:
			return true
		default:
			return false
		}
	}

	msg := err.Error()
	return strings.Contains(msg, "database disk image is malformed") ||
		strings.Contains(msg, "file is not a database")
}

// CheckIntegrity executes PRAGMA quick_check on dbpool and returns an error
// wrapping ErrCorrupt if the database reports any integrity failures.
func CheckIntegrity(dbpool *sql.DB) error {
	rows, err := dbpool.QueryContext(context.Background(), "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("pragma quick_check: %w", err)
	}
	defer rows.Close()

	var msgs []string
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			return fmt.Errorf("scan quick_check result: %w", err)
		}
		msgs = append(msgs, msg)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("quick_check rows: %w", err)
	}

	if len(msgs) != 1 || msgs[0] != "ok" {
		return fmt.Errorf("%w: pragma quick_check: %s", ErrCorrupt, strings.Join(msgs, "; "))
	}
	return nil
}

// OpenSqliteStoreWithMigration opens the SQLite store at db, runs postOpen (if
// provided), and automatically recovers from database corruption by
// quarantining corrupt files to *.corrupt.<ts> and restoring from the newest
// valid .backup file (or initializing a fresh database if none are valid).
func OpenSqliteStoreWithMigration(db string, postOpen func(*SqliteStore) error) (*SqliteStore, error) {
	return openSqliteStoreWithMigration(db, postOpen, zap.L())
}

func openSqliteStoreWithMigration(db string, postOpen func(*SqliteStore) error, logger *zap.Logger) (*SqliteStore, error) {
	if logger == nil {
		logger = zap.L()
	}
	if err := os.MkdirAll(filepath.Dir(db), 0700); err != nil {
		return nil, fmt.Errorf("create sqlite db directory: %w", err)
	}
	if !vfs.SupportsFileLocking {
		return nil, fmt.Errorf("file locking not supported")
	}

	dblock := flock.New(db + ".lock")
	locked, err := dblock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock sqlite db: %w", err)
	}
	if !locked {
		return nil, ErrLocked
	}

	unlockOnErr := true
	defer func() {
		if unlockOnErr {
			_ = dblock.Unlock()
		}
	}()

	store, err := openAndValidateStore(db, dblock, true, postOpen, logger)
	if err == nil {
		unlockOnErr = false
		return store, nil
	}
	if !IsCorruptionError(err) {
		if errors.Is(err, ErrLocked) {
			return nil, err
		}
		return nil, fmt.Errorf("open sqlite operation log %q (database left untouched; check filesystem/mount health, permissions, disk space, and backrest version): %w", db, err)
	}

	logger.Error("detected sqlite operation log corruption, attempting automatic recovery",
		zap.String("oplog_file", db),
		zap.Error(err),
	)

	quarantined, qErr := quarantinePaths(sqliteCompanionPaths(db))
	if qErr != nil {
		return nil, fmt.Errorf("quarantine corrupt sqlite db (%v): %w", err, qErr)
	}

	restoredStore, restoredFrom, err := restoreFromBackups(db, dblock, postOpen, logger)
	if err != nil {
		return nil, err
	}
	if restoredStore != nil {
		if bErr := restoredStore.backup(db, 3, false); bErr != nil {
			logger.Warn("failed to create backup after sqlite recovery",
				zap.String("oplog_file", db),
				zap.Error(bErr),
			)
		}
		logger.Warn("recovered sqlite operation log from backup after corruption; recent operations since that backup may need re-indexing, your restic repository backups are safe",
			zap.String("oplog_file", db),
			zap.String("restored_backup", restoredFrom),
			zap.Strings("quarantined_files", quarantined),
		)
		unlockOnErr = false
		return restoredStore, nil
	}

	if rmErr := removeSqliteFiles(db); rmErr != nil {
		return nil, fmt.Errorf("clean up before fresh sqlite db init: %w", rmErr)
	}
	freshStore, err := openAndValidateStore(db, dblock, true, postOpen, logger)
	if err != nil {
		return nil, fmt.Errorf("initialize fresh sqlite db after corruption recovery: %w", err)
	}

	logger.Warn("initialized fresh sqlite operation log after corruption because no valid backup was available; your backups stored in your restic repositories are safe and snapshots can be re-indexed from the UI",
		zap.String("oplog_file", db),
		zap.Strings("quarantined_files", quarantined),
	)
	unlockOnErr = false
	return freshStore, nil
}

func openAndValidateStore(db string, dblock *flock.Flock, allowBackup bool, postOpen func(*SqliteStore) error, logger *zap.Logger) (*SqliteStore, error) {
	if info, err := os.Stat(db); err == nil {
		if info.Size() == 0 {
			backups, _ := listBackupFiles(db, false)
			if len(backups) > 0 {
				return nil, fmt.Errorf("%w: database file %q is truncated (0 bytes)", ErrCorrupt, db)
			}
		} else if err := checkSqliteHeader(db, info.Size()); err != nil {
			// Reject non-SQLite files before sql.Open so SQLite cannot unlink -wal/-shm sidecars.
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat sqlite db %q: %w", db, err)
	}

	dbpool, err := kvstore.OpenSqlitePool(db)
	if err != nil {
		return nil, fmt.Errorf("open sqlite pool: %w", err)
	}

	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = dbpool.Close()
		}
	}()

	if err := CheckIntegrity(dbpool); err != nil {
		return nil, err
	}

	if err := kvstore.ConfigureSqlitePool(dbpool); err != nil {
		return nil, err
	}

	kvs, err := kvstore.NewSqliteKVStore(dbpool, "oplog_metadata")
	if err != nil {
		return nil, fmt.Errorf("create kvstore: %w", err)
	}

	ogidCache, _ := lru.New2Q[opGroupInfo, int64](128)
	store := &SqliteStore{
		dbpool:    dbpool,
		dblock:    dblock,
		ogidCache: ogidCache,
		kvstore:   kvs,
	}

	if err := store.init(); err != nil {
		return nil, err
	}
	if postOpen != nil {
		if err := postOpen(store); err != nil {
			return nil, err
		}
	}

	if allowBackup {
		if err := store.backup(db, 3, false); err != nil {
			return nil, fmt.Errorf("backup sqlite db: %w", err)
		}
	}

	// Chmod after init/postOpen so SQLite's -wal and -shm files already exist.
	kvstore.ChmodSqliteFiles(db)

	keepOpen = true
	return store, nil
}

func restoreFromBackups(db string, dblock *flock.Flock, postOpen func(*SqliteStore) error, logger *zap.Logger) (*SqliteStore, string, error) {
	backups, err := listBackupFiles(db, true)
	if err != nil {
		return nil, "", fmt.Errorf("list backup files: %w", err)
	}

	for _, backupPath := range backups {
		info, err := os.Stat(backupPath)
		if err != nil {
			return nil, "", fmt.Errorf("stat sqlite backup %q: %w", backupPath, err)
		}
		if info.Size() == 0 {
			logger.Warn("skipping corrupt sqlite backup candidate",
				zap.String("backup_file", backupPath),
				zap.Error(fmt.Errorf("%w: backup file is empty", ErrCorrupt)),
			)
			continue
		}

		if err := removeSqliteFiles(db); err != nil {
			return nil, "", fmt.Errorf("clean sqlite files before restore: %w", err)
		}
		if err := copyFile(backupPath, db); err != nil {
			return nil, "", fmt.Errorf("restore backup %q to %q: %w", backupPath, db, err)
		}

		store, err := openAndValidateStore(db, dblock, false, postOpen, logger)
		if err == nil {
			return store, backupPath, nil
		}

		_ = removeSqliteFiles(db)
		if !IsCorruptionError(err) {
			return nil, "", err
		}

		logger.Warn("skipping corrupt sqlite backup candidate",
			zap.String("backup_file", backupPath),
			zap.Error(err),
		)
	}

	return nil, "", nil
}

func checkSqliteHeader(path string, size int64) error {
	if size < 100 {
		return fmt.Errorf("%w: file too small (%d bytes)", ErrCorrupt, size)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [16]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return fmt.Errorf("read sqlite header: %w", err)
	}
	if !bytes.Equal(hdr[:], []byte("SQLite format 3\x00")) {
		return fmt.Errorf("%w: invalid sqlite header", ErrCorrupt)
	}
	return nil
}

func listBackupFiles(db string, descending bool) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(db), fmt.Sprintf("%s-*.backup", filepath.Base(db))))
	if err != nil {
		return nil, err
	}
	slices.Sort(matches)
	if descending {
		slices.Reverse(matches)
	}
	return matches, nil
}

func sqliteCompanionPaths(db string) []string {
	return []string{db, db + "-wal", db + "-shm", db + "-journal"}
}

func quarantinePaths(paths []string) ([]string, error) {
	ts := fmt.Sprintf("%s.%04d", time.Now().Format("20060102.150405.000"), backupSeq.Add(1)%10000)
	var quarantined []string
	for _, src := range paths {
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return quarantined, fmt.Errorf("stat %q: %w", src, err)
		}
		dst := fmt.Sprintf("%s.corrupt.%s", src, ts)
		if err := os.Rename(src, dst); err != nil {
			return quarantined, fmt.Errorf("rename %q to %q: %w", src, dst, err)
		}
		quarantined = append(quarantined, dst)
	}
	return quarantined, nil
}

func removeSqliteFiles(db string) error {
	for _, p := range sqliteCompanionPaths(db) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
