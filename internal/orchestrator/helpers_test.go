package orchestrator

import (
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
)

// newTestOrch creates an Orchestrator for cfg (the default config if nil) over
// an in-memory oplog and a temporary log store. resticBin may be "".
func newTestOrch(t *testing.T, cfg *v1.Config, resticBin string, opts ...Option) (*Orchestrator, *oplog.OpLog, *config.ConfigManager) {
	t.Helper()
	if cfg == nil {
		cfg = config.NewDefaultConfig()
	}
	cfg.Version = migrations.CurrentVersion
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	log := newTestOpLog(t)
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	orch, err := NewOrchestrator(resticBin, cfgMgr, log, ls, opts...)
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	return orch, log, cfgMgr
}

func newTestOpLog(t testing.TB) *oplog.OpLog {
	t.Helper()
	log, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	return log
}

// fakeClock is a settable clock for WithClock and the scheduler.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(now time.Time) *fakeClock { return &fakeClock{now: now} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
