package orchestrator

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"google.golang.org/protobuf/proto"
)

// configState owns the active configuration, engine registry, cached
// RepoOrchestrator instances, and ephemeral in-memory plan pause state.
type configState struct {
	mu                sync.Mutex
	engines           *repo.EngineRegistry
	config            *v1.Config
	repoOrchestrators map[string]*repo.RepoOrchestrator
	pausedPlans       map[string]time.Time // planID -> pausedUntil; protected by mu.
}

func newConfigState(engines *repo.EngineRegistry) *configState {
	if engines == nil {
		engines = repo.NewEngineRegistry()
	}
	return &configState{
		engines:           engines,
		repoOrchestrators: make(map[string]*repo.RepoOrchestrator),
		pausedPlans:       make(map[string]time.Time),
	}
}

func (s *configState) Engines() *repo.EngineRegistry {
	if s == nil {
		return nil
	}
	return s.engines
}

func (s *configState) Capabilities() *v1.CapabilitiesResponse {
	if s == nil {
		return (*repo.EngineRegistry)(nil).Capabilities()
	}
	return s.engines.Capabilities()
}

func (s *configState) NewRepoOrchestrator(cfg *v1.Config, repoProto *v1.Repo) (*repo.RepoOrchestrator, error) {
	if s == nil || s.engines == nil {
		return nil, fmt.Errorf("create repo orchestrator: %w", repo.ErrEngineNotAvailable)
	}
	return s.engines.NewRepoOrchestrator(cfg, repoProto)
}

func (s *configState) Config() *v1.Config {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config == nil {
		return nil
	}
	return proto.Clone(s.config).(*v1.Config)
}

func (s *configState) InstanceID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.config.GetInstance()
}

// Apply updates the active configuration (stripping pending repos without GUIDs),
// resets cached RepoOrchestrators, and prunes expired or deleted plan pauses.
func (s *configState) Apply(cfg *v1.Config, now time.Time) (activeCfg *v1.Config, changed bool, prunedPaused bool, err error) {
	if cfg == nil {
		return nil, false, false, errors.New("config is nil")
	}
	activeCfg = withoutPendingRepos(cfg)

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.config != nil && proto.Equal(s.config, activeCfg) {
		return activeCfg, false, false, nil
	}
	s.config = proto.Clone(activeCfg).(*v1.Config)
	s.repoOrchestrators = make(map[string]*repo.RepoOrchestrator)
	beforePaused := len(s.pausedPlans)
	maps.DeleteFunc(s.pausedPlans, func(planID string, until time.Time) bool {
		return !until.After(now) || config.FindPlan(s.config, planID) == nil
	})
	prunedPaused = len(s.pausedPlans) != beforePaused
	return proto.Clone(s.config).(*v1.Config), true, prunedPaused, nil
}

func (s *configState) GetRepoOrchestrator(repoID string) (*repo.RepoOrchestrator, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if r, ok := s.repoOrchestrators[repoID]; ok {
		return r, nil
	}

	repoProto := config.FindRepo(s.config, repoID)
	if repoProto == nil {
		return nil, fmt.Errorf("get repo %q: %w", repoID, ErrRepoNotFound)
	}

	r, err := s.NewRepoOrchestrator(s.config, repoProto)
	if err != nil {
		return nil, fmt.Errorf("get repo %q: %w", repoID, err)
	}
	if s.repoOrchestrators == nil {
		s.repoOrchestrators = make(map[string]*repo.RepoOrchestrator)
	}
	s.repoOrchestrators[repoID] = r
	return r, nil
}

func (s *configState) GetRepo(repoID string) (*v1.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r := config.FindRepo(s.config, repoID)
	if r == nil {
		return nil, fmt.Errorf("get repo %q: %w", repoID, ErrRepoNotFound)
	}
	return r, nil
}

func (s *configState) GetRepoByGUID(guid string) (*v1.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r := config.FindRepoByGUID(s.config, guid)
	if r == nil {
		return nil, fmt.Errorf("get repo by guid %q: %w", guid, ErrRepoNotFound)
	}
	return r, nil
}

func (s *configState) GetPlan(planID string) (*v1.Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	plan := config.FindPlan(s.config, planID)
	if plan == nil {
		return nil, fmt.Errorf("get plan %q: %w", planID, ErrPlanNotFound)
	}
	return plan, nil
}

// PlanPausedUntil returns the active in-memory pause expiration for planID, or
// the zero time if not paused or expired.
func (s *configState) PlanPausedUntil(planID string, now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.pausedPlans[planID]
	if !ok || !until.After(now) {
		delete(s.pausedPlans, planID)
		return time.Time{}
	}
	return until
}

// RuntimeState snapshots ephemeral in-memory pause state alongside clock/timezone metadata.
func (s *configState) RuntimeState(now time.Time) *v1.RuntimeState {
	s.mu.Lock()
	maps.DeleteFunc(s.pausedPlans, func(_ string, until time.Time) bool {
		return !until.After(now)
	})
	paused := make(map[string]int64, len(s.pausedPlans))
	for id, until := range s.pausedPlans {
		paused[id] = until.UnixMilli()
	}
	s.mu.Unlock()
	return BuildRuntimeState(now, paused)
}

// SetPlanPause updates or clears an in-memory pause for planID.
func (s *configState) SetPlanPause(planID string, duration time.Duration, now time.Time) (*v1.RuntimeState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if config.FindPlan(s.config, planID) == nil {
		return nil, fmt.Errorf("pause plan %q: %w", planID, ErrPlanNotFound)
	}

	if s.pausedPlans == nil {
		s.pausedPlans = make(map[string]time.Time)
	}
	if duration <= 0 {
		delete(s.pausedPlans, planID)
	} else {
		s.pausedPlans[planID] = now.Add(duration)
	}
	maps.DeleteFunc(s.pausedPlans, func(_ string, until time.Time) bool {
		return !until.After(now)
	})
	paused := make(map[string]int64, len(s.pausedPlans))
	for id, until := range s.pausedPlans {
		paused[id] = until.UnixMilli()
	}
	return BuildRuntimeState(now, paused), nil
}

func serverTimezoneName(now time.Time) string {
	if loc := now.Location().String(); loc != "" && loc != "Local" {
		return loc
	}
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		return strings.TrimPrefix(tz, ":")
	}
	if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, iana, ok := strings.Cut(filepath.ToSlash(target), "zoneinfo/"); ok && iana != "" {
			return iana
		}
	}
	name, _ := now.Zone()
	return name
}

// BuildRuntimeState snapshots ephemeral runtime state alongside server clock and timezone metadata.
func BuildRuntimeState(now time.Time, pausedPlans map[string]int64) *v1.RuntimeState {
	_, offset := now.Zone()
	return &v1.RuntimeState{
		PausedPlansUntilMs:          pausedPlans,
		ServerTimeMs:                now.UnixMilli(),
		ServerTimezone:              serverTimezoneName(now),
		ServerTimezoneOffsetSeconds: int32(offset),
	}
}
