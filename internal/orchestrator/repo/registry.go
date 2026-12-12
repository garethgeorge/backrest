package repo

import (
	"errors"
	"fmt"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
)

// ErrEngineNotAvailable is returned when a repository requests a backup engine
// that is not registered or enabled on the server.
var ErrEngineNotAvailable = errors.New("backup engine is not available")

var knownEngines = []Engine{EngineRestic, EngineRustic}

// EngineConfig configures a registered backup engine binary and optional version
// resolution behavior.
type EngineConfig struct {
	BinPath      string
	Version      string                               // optional pre-resolved version; skips VersionProbe when non-empty
	VersionProbe func(binPath string) (string, error) // optional lazy probe run at most once via sync.Once
}

// EngineInfo describes the availability and resolved version of a backup engine.
type EngineInfo struct {
	Engine    Engine
	BinPath   string
	Available bool
	Version   string
}

type engineEntry struct {
	binPath      string
	versionProbe func(binPath string) (string, error)
	versionOnce  sync.Once
	version      string
}

func (e *engineEntry) resolveVersion() string {
	e.versionOnce.Do(func() {
		if e.version != "" || e.versionProbe == nil {
			return
		}
		if v, err := e.versionProbe(e.binPath); err == nil {
			e.version = v
		}
	})
	return e.version
}

// EngineRegistry stores configured backup engine binaries, caches resolved
// engine versions, reports capabilities, and constructs RepoOrchestrators.
type EngineRegistry struct {
	mu             sync.RWMutex
	entries        map[Engine]*engineEntry
	securityPolicy *security.Policy
}

// NewEngineRegistry returns an empty EngineRegistry safe for concurrent use.
func NewEngineRegistry() *EngineRegistry {
	return &EngineRegistry{
		entries: make(map[Engine]*engineEntry),
	}
}

// WithSecurityPolicy configures the security.Policy attached to RepoOrchestrators
// constructed from this registry and returns r for chaining.
func (r *EngineRegistry) WithSecurityPolicy(p *security.Policy) *EngineRegistry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.securityPolicy = p
	return r
}

// SecurityPolicy returns the configured security Policy, if any.
func (r *EngineRegistry) SecurityPolicy() *security.Policy {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.securityPolicy
}

// Register configures engine with cfg and returns r for chaining.
// Passing an empty BinPath unregisters engine.
func (r *EngineRegistry) Register(engine Engine, cfg EngineConfig) *EngineRegistry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[Engine]*engineEntry)
	}
	if cfg.BinPath == "" {
		delete(r.entries, engine)
		return r
	}
	r.entries[engine] = &engineEntry{
		binPath:      cfg.BinPath,
		version:      cfg.Version,
		versionProbe: cfg.VersionProbe,
	}
	return r
}

// Available reports whether engine is registered with a non-empty binary path.
func (r *EngineRegistry) Available(engine Engine) bool {
	_, ok := r.BinPath(engine)
	return ok
}

// BinPath returns the configured binary path for engine without invoking any
// version probe.
func (r *EngineRegistry) BinPath(engine Engine) (string, bool) {
	if r == nil {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry := r.entries[engine]
	if entry == nil || entry.binPath == "" {
		return "", false
	}
	return entry.binPath, true
}

// Info returns availability and lazily-probed version metadata for engine.
func (r *EngineRegistry) Info(engine Engine) EngineInfo {
	if r == nil {
		return EngineInfo{Engine: engine}
	}
	r.mu.RLock()
	entry := r.entries[engine]
	r.mu.RUnlock()
	if entry == nil || entry.binPath == "" {
		return EngineInfo{Engine: engine}
	}
	return EngineInfo{
		Engine:    engine,
		BinPath:   entry.binPath,
		Available: true,
		Version:   entry.resolveVersion(),
	}
}

// Capabilities builds a CapabilitiesResponse describing all known engines.
func (r *EngineRegistry) Capabilities() *v1.CapabilitiesResponse {
	engines := make([]*v1.CapabilitiesResponse_EngineInfo, 0, len(knownEngines))
	for _, eng := range knownEngines {
		info := r.Info(eng)
		engines = append(engines, &v1.CapabilitiesResponse_EngineInfo{
			Engine:    eng.ToProto(),
			Available: info.Available,
			Version:   info.Version,
		})
	}
	return &v1.CapabilitiesResponse{Engines: engines}
}

// NewRepoOrchestrator constructs a RepoOrchestrator for repoProto using the
// binary registered for its engine, returning ErrEngineNotAvailable if unset.
func (r *EngineRegistry) NewRepoOrchestrator(cfg *v1.Config, repoProto *v1.Repo) (*RepoOrchestrator, error) {
	engine := EngineFromProto(repoProto)
	binPath, ok := r.BinPath(engine)
	if !ok {
		if engine == EngineRustic {
			return nil, fmt.Errorf("%w: repo %q uses rustic engine, which is not enabled on this server (start backrest with --enable-rustic or BACKREST_ENABLE_RUSTIC=true)", ErrEngineNotAvailable, repoProto.GetId())
		}
		return nil, fmt.Errorf("%w: repo %q uses engine %q, which is not available on this server", ErrEngineNotAvailable, repoProto.GetId(), engine)
	}
	r.mu.RLock()
	pol := r.securityPolicy
	r.mu.RUnlock()
	return NewRepoOrchestratorWithPolicy(cfg, repoProto, engine, binPath, pol)
}
