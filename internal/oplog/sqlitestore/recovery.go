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
	"runtime"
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

var sqliteMagicHeader = []byte("SQLite format 3\x00")

// IsCorruptionError reports whether err represents SQLite database or operation
// data corruption (rather than lock contention, permission errors, disk full, or
// schema downgrade errors).
func IsCorruptionError(err error) bool {
	if err == nil {
		return false
	}

	// Never treat lock contention, permission denial, disk-full, or read-only
	// filesystem errors as database corruption.
	if errors.Is(err, ErrLocked) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.EDQUOT) {
		return false
	}

	var extCode sqlite3.ExtendedErrorCode
	if errors.As(err, &extCode) {
		switch extCode {
		case sqlite3.IOERR_ACCESS,
			sqlite3.IOERR_LOCK,
			sqlite3.IOERR_RDLOCK,
			sqlite3.IOERR_UNLOCK,
			sqlite3.IOERR_SHMLOCK,
			sqlite3.IOERR_BLOCKED,
			sqlite3.IOERR_CHECKRESERVEDLOCK,
			sqlite3.IOERR_NOMEM,
			sqlite3.IOERR_AUTH,
			sqlite3.IOERR_GETTEMPPATH:
			return false
		}
	}

	var errCode sqlite3.ErrorCode
	if errors.As(err, &errCode) {
		switch errCode {
		case sqlite3.PERM,
			sqlite3.BUSY,
			sqlite3.LOCKED,
			sqlite3.READONLY,
			sqlite3.FULL,
			sqlite3.NOMEM,
			sqlite3.CANTOPEN,
			sqlite3.AUTH,
			sqlite3.INTERRUPT,
			sqlite3.ABORT:
			return false
		}
	}

	if errors.Is(err, ErrCorrupt) ||
		errors.Is(err, sqlite3.CORRUPT) ||
		errors.Is(err, sqlite3.NOTADB) ||
		errors.Is(err, sqlite3.IOERR) {
		return true
	}

	msg := err.Error()
	return strings.Contains(msg, "database disk image is malformed") ||
		strings.Contains(msg, "file is not a database") ||
		strings.Contains(msg, "disk I/O error") ||
		strings.Contains(msg, "unmarshal operation bytes") ||
		strings.Contains(msg, "deserializing operation") ||
		strings.Contains(msg, "version bytes length is not 8")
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

	store, err := openAndValidateStore(db, dblock, true, postOpen)
	if err == nil {
		unlockOnErr = false
		return store, nil
	}
	if !IsCorruptionError(err) {
		return nil, err
	}

	zap.L().Error("detected sqlite operation log corruption, attempting automatic recovery",
		zap.String("oplog_file", db),
		zap.Error(err),
	)

	quarantined, qErr := quarantineSqliteFiles(db)
	if qErr != nil {
		return nil, fmt.Errorf("quarantine corrupt sqlite db (%v): %w", err, qErr)
	}

	restoredStore, restoredFrom, err := restoreFromBackups(db, dblock, postOpen, &quarantined)
	if err != nil {
		return nil, err
	}
	if restoredStore != nil {
		if bErr := restoredStore.backup(db, 3, false); bErr != nil {
			zap.L().Warn("failed to create backup after sqlite recovery",
				zap.String("oplog_file", db),
				zap.Error(bErr),
			)
		}
		zap.L().Warn("recovered sqlite operation log from backup after corruption; recent operations since that backup may need re-indexing, your restic repository backups are safe",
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
	freshStore, err := openAndValidateStore(db, dblock, true, postOpen)
	if err != nil {
		return nil, fmt.Errorf("initialize fresh sqlite db after corruption recovery: %w", err)
	}

	zap.L().Warn("initialized fresh sqlite operation log after corruption because no valid backup was available; your backups stored in your restic repositories are safe and snapshots can be re-indexed from the UI",
		zap.String("oplog_file", db),
		zap.Strings("quarantined_files", quarantined),
	)
	unlockOnErr = false
	return freshStore, nil
}

func openAndValidateStore(db string, dblock *flock.Flock, allowBackup bool, postOpen func(*SqliteStore) error) (*SqliteStore, error) {
	if info, err := os.Stat(db); err == nil {
		if info.Size() == 0 {
			backups, _ := listBackupFiles(db)
			if len(backups) > 0 {
				return nil, fmt.Errorf("%w: database file %q is truncated (0 bytes)", ErrCorrupt, db)
			}
		} else if err := checkSqliteFileHeader(db); err != nil {
			// Check the header before opening SQLite so an invalid file (e.g. -shm
			// renamed to oplog.sqlite or random bytes) is detected before SQLite can
			// unlink companion -wal/-shm sidecars.
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat sqlite db %q: %w", db, err)
	}

	dbpool, err := sql.Open("sqlite3", db)
	if err != nil {
		return nil, fmt.Errorf("open sqlite pool: %w", err)
	}

	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = dbpool.Close()
		}
	}()

	if vfs.SupportsSharedMemory {
		_, err = dbpool.ExecContext(context.Background(), `
			PRAGMA journal_mode = WAL;
			PRAGMA synchronous = NORMAL;
		`)
		if err != nil {
			return nil, fmt.Errorf("run multiline query: %w", err)
		}
	}
	if runtime.GOOS == "darwin" {
		_, err = dbpool.ExecContext(context.Background(), "PRAGMA checkpoint_fullfsync = 1")
		if err != nil {
			return nil, fmt.Errorf("run multiline query: %w", err)
		}
	}

	if err := CheckIntegrity(dbpool); err != nil {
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

	var createdBackup string
	var toDelete []string
	if allowBackup {
		createdBackup, toDelete, err = store.prepareBackup(db, 3, false)
		if err != nil {
			return nil, fmt.Errorf("backup sqlite db: %w", err)
		}
	}

	removeCreatedBackup := func() {
		if createdBackup != "" {
			_ = os.Remove(createdBackup)
		}
	}

	if err := store.init(); err != nil {
		removeCreatedBackup()
		return nil, err
	}
	if postOpen != nil {
		if err := postOpen(store); err != nil {
			removeCreatedBackup()
			return nil, err
		}
	}

	for _, oldBackup := range toDelete {
		if err := os.Remove(oldBackup); err != nil && !errors.Is(err, os.ErrNotExist) {
			zap.L().Warn("failed to delete old backup",
				zap.String("backup_file", oldBackup),
				zap.Error(err),
			)
		}
	}

	keepOpen = true
	return store, nil
}

func restoreFromBackups(db string, dblock *flock.Flock, postOpen func(*SqliteStore) error, quarantined *[]string) (*SqliteStore, string, error) {
	backups, err := listBackupFiles(db)
	if err != nil {
		return nil, "", fmt.Errorf("list backup files: %w", err)
	}

	for _, backupPath := range backups {
		if err := checkSqliteFileHeader(backupPath); err != nil {
			if !IsCorruptionError(err) {
				return nil, "", err
			}
			if qPath, qErr := quarantineSingleFile(backupPath); qErr == nil && qPath != "" {
				*quarantined = append(*quarantined, qPath)
			}
			zap.L().Warn("skipping invalid sqlite backup candidate",
				zap.String("backup_file", backupPath),
				zap.Error(err),
			)
			continue
		}

		if err := removeSqliteFiles(db); err != nil {
			return nil, "", fmt.Errorf("clean sqlite files before restore: %w", err)
		}
		if err := copyFileAtomic(backupPath, db); err != nil {
			return nil, "", fmt.Errorf("restore backup %q to %q: %w", backupPath, db, err)
		}

		store, err := openAndValidateStore(db, dblock, false, postOpen)
		if err == nil {
			return store, backupPath, nil
		}

		_ = removeSqliteFiles(db)
		if !IsCorruptionError(err) {
			return nil, "", err
		}

		if qPath, qErr := quarantineSingleFile(backupPath); qErr == nil && qPath != "" {
			*quarantined = append(*quarantined, qPath)
		}
		zap.L().Warn("skipping corrupt sqlite backup candidate",
			zap.String("backup_file", backupPath),
			zap.Error(err),
		)
	}

	return nil, "", nil
}

func globBackupFilesAscending(db string) ([]string, error) {
	dir := filepath.Dir(db)
	base := filepath.Base(db)
	matches, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("%s-*.backup", base)))
	if err != nil {
		return nil, err
	}
	slices.Sort(matches)
	return matches, nil
}

func listBackupFiles(db string) ([]string, error) {
	matches, err := globBackupFilesAscending(db)
	if err != nil {
		return nil, err
	}
	slices.Reverse(matches)
	return matches, nil
}

func checkSqliteFileHeader(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() < 100 {
		return fmt.Errorf("%w: file too small (%d bytes)", ErrCorrupt, info.Size())
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	var header [16]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return fmt.Errorf("read sqlite header: %w", err)
	}
	if !bytes.Equal(header[:], sqliteMagicHeader) {
		return fmt.Errorf("%w: invalid sqlite header", ErrCorrupt)
	}
	return nil
}

func sqliteCompanionPaths(db string) []string {
	return []string{
		db,
		db + "-wal",
		db + "-shm",
		db + "-journal",
	}
}

func quarantineSqliteFiles(db string) ([]string, error) {
	return quarantinePaths(sqliteCompanionPaths(db))
}

func quarantineSingleFile(path string) (string, error) {
	quarantined, err := quarantinePaths([]string{path})
	if err != nil || len(quarantined) == 0 {
		return "", err
	}
	return quarantined[0], nil
}

func quarantinePaths(paths []string) ([]string, error) {
	ts, err := uniqueCorruptTimestamp(paths)
	if err != nil {
		return nil, err
	}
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

func uniqueCorruptTimestamp(paths []string) (string, error) {
	const maxUniqueAttempts = 10000
	ts := time.Now().Format("20060102.150405.000")
	suffix := ts
	for i := 1; i <= maxUniqueAttempts; i++ {
		conflict := false
		for _, p := range paths {
			dst := fmt.Sprintf("%s.corrupt.%s", p, suffix)
			_, err := os.Stat(dst)
			if err == nil {
				conflict = true
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("stat quarantine path %q: %w", dst, err)
			}
		}
		if !conflict {
			return suffix, nil
		}
		suffix = fmt.Sprintf("%s.%d", ts, i)
	}
	return "", fmt.Errorf("could not allocate unique quarantine suffix for %v", paths)
}

func removeSqliteFiles(db string) error {
	for _, p := range sqliteCompanionPaths(db) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmpFile, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".restore-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := io.Copy(tmpFile, in); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}
