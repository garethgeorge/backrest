package kvstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3/vfs"
	"github.com/ncruces/go-sqlite3/vfs/memdb"
	"go.uber.org/zap"
)

func NewSqliteDbForKvStore(db string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(db), 0700); err != nil {
		return nil, fmt.Errorf("create sqlite db directory: %v", err)
	}
	if !vfs.SupportsFileLocking {
		return nil, fmt.Errorf("file locking not supported")
	}
	dbpool, err := sql.Open("sqlite3", db)
	if err != nil {
		return nil, fmt.Errorf("open sqlite pool: %w", err)
	}
	if err := ConfigureSqlitePool(dbpool); err != nil {
		_ = dbpool.Close()
		return nil, err
	}
	ChmodSqliteFiles(db)
	return dbpool, nil
}

// ChmodSqliteFiles restricts a SQLite database and its companion files to 0600 (best-effort).
func ChmodSqliteFiles(db string) {
	if db == "" || db == ":memory:" || strings.HasPrefix(db, "file:") {
		return
	}
	for _, p := range []string{db, db + "-wal", db + "-shm", db + "-journal"} {
		if err := os.Chmod(p, 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
			zap.L().Warn("chmod(0600) sqlite file failed", zap.String("path", p), zap.Error(err))
		}
	}
}

// ConfigureSqlitePool configures SQLite connection pool pragmas for WAL mode.
func ConfigureSqlitePool(dbpool *sql.DB) error {
	if vfs.SupportsSharedMemory {
		_, err := dbpool.ExecContext(context.Background(), `
			PRAGMA journal_mode = WAL;
			PRAGMA synchronous = NORMAL;
		`)
		if err != nil {
			return fmt.Errorf("run multiline query: %w", err)
		}
	}
	if runtime.GOOS == "darwin" {
		if _, err := dbpool.ExecContext(context.Background(), "PRAGMA checkpoint_fullfsync = 1"); err != nil {
			return fmt.Errorf("run multiline query: %w", err)
		}
	}
	return nil
}

func NewInMemorySqliteDbForKvStore(t testing.TB) *sql.DB {
	dbpool, err := sql.Open("sqlite3", memdb.TestDB(t))
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	_, err = dbpool.ExecContext(context.Background(), `
			PRAGMA journal_mode = WAL;
			PRAGMA synchronous = NORMAL;
		`)
	if err != nil {
		t.Fatalf("failed to set pragmas: %v", err)
	}
	return dbpool
}
