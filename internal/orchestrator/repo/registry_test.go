package repo

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestEngineRegistry_RegisterAvailableAndNilSafety(t *testing.T) {
	t.Parallel()

	var nilReg *EngineRegistry
	if nilReg.Available(EngineRestic) {
		t.Fatalf("nil registry reported EngineRestic available")
	}
	if bin, ok := nilReg.BinPath(EngineRustic); ok || bin != "" {
		t.Fatalf("nil registry BinPath = (%q, %v), want (\"\", false)", bin, ok)
	}
	if info := nilReg.Info(EngineRestic); info.Available || info.Version != "" {
		t.Fatalf("nil registry Info = %+v, want unavailable", info)
	}
	if caps := nilReg.Capabilities(); len(caps.GetEngines()) != 2 || caps.GetEngines()[0].GetAvailable() || caps.GetEngines()[1].GetAvailable() {
		t.Fatalf("nil registry Capabilities = %+v, want 2 unavailable engines", caps)
	}
	if _, err := nilReg.NewRepoOrchestrator(&v1.Config{Instance: "inst"}, &v1.Repo{Id: "r1"}); !errors.Is(err, ErrEngineNotAvailable) {
		t.Fatalf("nil registry NewRepoOrchestrator err = %v, want ErrEngineNotAvailable", err)
	}

	reg := NewEngineRegistry().
		Register(EngineRestic, EngineConfig{BinPath: "/usr/bin/restic"}).
		Register(EngineRustic, EngineConfig{BinPath: "/usr/bin/rustic"})

	if !reg.Available(EngineRestic) || !reg.Available(EngineRustic) {
		t.Fatalf("expected both engines available after Register")
	}
	if bin, ok := reg.BinPath(EngineRestic); !ok || bin != "/usr/bin/restic" {
		t.Fatalf("BinPath(restic) = (%q, %v), want (/usr/bin/restic, true)", bin, ok)
	}

	// Registering with an empty BinPath unregisters the engine.
	reg.Register(EngineRustic, EngineConfig{})
	if reg.Available(EngineRustic) {
		t.Fatalf("expected EngineRustic to be unregistered when BinPath is empty")
	}
	if bin, ok := reg.BinPath(EngineRustic); ok || bin != "" {
		t.Fatalf("BinPath(rustic) after unregister = (%q, %v), want (\"\", false)", bin, ok)
	}
}

func TestEngineRegistry_LazyVersionProbeOnceAndPreResolved(t *testing.T) {
	t.Parallel()

	var probes atomic.Int32
	reg := NewEngineRegistry().
		Register(EngineRestic, EngineConfig{
			BinPath: "/usr/bin/restic",
			Version: "0.18.1",
			VersionProbe: func(string) (string, error) {
				probes.Add(1)
				return "should-not-run", nil
			},
		}).
		Register(EngineRustic, EngineConfig{
			BinPath: "/usr/bin/rustic",
			VersionProbe: func(bin string) (string, error) {
				probes.Add(1)
				return "0.12.0-" + bin, nil
			},
		})

	// Available and BinPath must not invoke VersionProbe.
	if !reg.Available(EngineRustic) {
		t.Fatalf("expected EngineRustic available")
	}
	if _, ok := reg.BinPath(EngineRustic); !ok {
		t.Fatalf("expected BinPath(EngineRustic) true")
	}
	if got := probes.Load(); got != 0 {
		t.Fatalf("expected 0 probes on Available/BinPath, got %d", got)
	}

	// Concurrent Capabilities and Info calls must invoke rustic probe exactly once.
	const callers = 16
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				caps := reg.Capabilities()
				if len(caps.Engines) != 2 || caps.Engines[0].Version != "0.18.1" || caps.Engines[1].Version != "0.12.0-/usr/bin/rustic" {
					t.Errorf("unexpected Capabilities: %+v", caps.Engines)
				}
			} else {
				info := reg.Info(EngineRustic)
				if !info.Available || info.Version != "0.12.0-/usr/bin/rustic" {
					t.Errorf("unexpected Info(rustic): %+v", info)
				}
			}
		}(i)
	}
	wg.Wait()

	if got := probes.Load(); got != 1 {
		t.Fatalf("expected exactly 1 probe invocation across concurrent callers, got %d", got)
	}
}

func TestEngineRegistry_VersionProbeFailureCached(t *testing.T) {
	t.Parallel()

	var probes atomic.Int32
	reg := NewEngineRegistry().Register(EngineRestic, EngineConfig{
		BinPath: "/bad/restic",
		VersionProbe: func(string) (string, error) {
			probes.Add(1)
			return "", errors.New("boom")
		},
	})

	_ = reg.Info(EngineRestic)
	_ = reg.Capabilities()
	if got := probes.Load(); got != 1 {
		t.Fatalf("expected failed probe to run once, got %d", got)
	}
	if info := reg.Info(EngineRestic); !info.Available || info.Version != "" {
		t.Fatalf("expected Available=true and empty Version on failed probe, got %+v", info)
	}
}

func TestEngineRegistry_CapabilitiesOrdering(t *testing.T) {
	t.Parallel()

	reg := NewEngineRegistry().Register(EngineRustic, EngineConfig{
		BinPath: "/bin/rustic",
		Version: "0.12.0",
	})

	caps := reg.Capabilities()
	if len(caps.Engines) != 2 {
		t.Fatalf("len(caps.Engines) = %d, want 2", len(caps.Engines))
	}
	if caps.Engines[0].Engine != v1.Repo_ENGINE_RESTIC || caps.Engines[0].Available {
		t.Fatalf("caps.Engines[0] = %+v, want unavailable restic", caps.Engines[0])
	}
	if caps.Engines[1].Engine != v1.Repo_ENGINE_RUSTIC || !caps.Engines[1].Available || caps.Engines[1].Version != "0.12.0" {
		t.Fatalf("caps.Engines[1] = %+v, want available rustic 0.12.0", caps.Engines[1])
	}
}

func TestEngineRegistry_NewRepoOrchestratorUnavailableError(t *testing.T) {
	t.Parallel()

	reg := NewEngineRegistry().Register(EngineRestic, EngineConfig{BinPath: "/bin/restic"})
	cfg := &v1.Config{Instance: "inst"}

	if _, err := reg.NewRepoOrchestrator(cfg, &v1.Repo{
		Id:       "rustic-repo",
		Engine:   v1.Repo_ENGINE_RUSTIC,
		Uri:      t.TempDir(),
		Password: "pw",
	}); !errors.Is(err, ErrEngineNotAvailable) || !strings.Contains(err.Error(), "--enable-rustic") {
		t.Fatalf("NewRepoOrchestrator(rustic when disabled) err = %v, want ErrEngineNotAvailable with --enable-rustic", err)
	}

	emptyReg := NewEngineRegistry()
	if _, err := emptyReg.NewRepoOrchestrator(cfg, &v1.Repo{
		Id:  "restic-repo",
		Uri: t.TempDir(),
	}); !errors.Is(err, ErrEngineNotAvailable) {
		t.Fatalf("NewRepoOrchestrator(restic when disabled) err = %v, want ErrEngineNotAvailable", err)
	}
}
