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

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/vfs"
	"github.com/ncruces/go-sqlite3/vfs/memdb"
	"go.uber.org/zap"
)

// OpenSqlitePool opens a SQLite connection pool and applies per-connection
// pragmas to every connection created by the pool without mutating the
// database file (safe before integrity checks or PRAGMA auto_vacuum).
// Call ConfigureSqlitePool after any pre-WAL checks/pragmas to enable WAL mode.
func OpenSqlitePool(db string) (*sql.DB, error) {
	return driver.Open(db, func(c *sqlite3.Conn) error {
		if vfs.SupportsSharedMemory {
			if err := c.Exec(`PRAGMA synchronous = NORMAL;`); err != nil {
				return fmt.Errorf("set synchronous pragma: %w", err)
			}
		}
		if runtime.GOOS == "darwin" {
			if err := c.Exec(`PRAGMA checkpoint_fullfsync = 1;`); err != nil {
				return fmt.Errorf("set checkpoint_fullfsync pragma: %w", err)
			}
		}
		return nil
	})
}

func NewSqliteDbForKvStore(db string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(db), 0700); err != nil {
		return nil, fmt.Errorf("create sqlite db directory: %v", err)
	}
	if !vfs.SupportsFileLocking {
		return nil, fmt.Errorf("file locking not supported")
	}
	dbpool, err := OpenSqlitePool(db)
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

// ConfigureSqlitePool sets database-level pragmas (WAL journal mode) on dbpool.
// Per-connection pragmas (synchronous, checkpoint_fullfsync) should be applied
// via OpenSqlitePool so every connection in the pool receives them.
func ConfigureSqlitePool(dbpool *sql.DB) error {
	if vfs.SupportsSharedMemory {
		if _, err := dbpool.ExecContext(context.Background(), `PRAGMA journal_mode = WAL;`); err != nil {
			return fmt.Errorf("set journal_mode pragma: %w", err)
		}
	}
	return nil
}

func NewInMemorySqliteDbForKvStore(t testing.TB) *sql.DB {
	dbpool, err := OpenSqlitePool(memdb.TestDB(t))
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	if err := ConfigureSqlitePool(dbpool); err != nil {
		_ = dbpool.Close()
		t.Fatalf("failed to configure pragmas: %v", err)
	}
	return dbpool
}
