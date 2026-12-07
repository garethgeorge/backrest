package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

const (
	defaultEventDebounce     = 30 * time.Second
	defaultEventBackoffMin   = 5 * time.Second
	defaultEventBackoffMax   = 60 * time.Second
	defaultUnsupportedEvents = 10 * time.Minute
)

// ConfigRefresher notifies the orchestrator when background Docker sync updates config.
type ConfigRefresher interface {
	RefreshConfig() error
}

// Manager discovers Docker containers, synchronizes configured Docker backup plans on diffs,
// and resolves directly readable backup paths before restic runs.
type Manager struct {
	client             *Client
	configMgr          *config.ConfigManager
	refresher          ConfigRefresher
	eventDebounce      time.Duration
	eventBackoffMin    time.Duration
	eventBackoffMax    time.Duration
	unsupportedBackoff time.Duration
	probeReadable      func(string) bool
	selfDetect         func([]ContainerInspect) (bool, []PathMapping)

	syncMu          sync.Mutex
	prevAvailable   *bool
	selfSyncMu      sync.Mutex
	lastSyncedPlans []*v1.Plan

	cacheMu         sync.RWMutex
	hasSynced       bool
	available       bool
	lastError       string
	serverVersion   string
	lastSyncedMs    int64
	containers      []*v1.DockerContainer
	selfInContainer bool
	selfMappings    []PathMapping

	OnChange eventemitter.EventEmitter[struct{}]
}

// OnContainersChanged returns the emitter notified whenever Docker container discovery state updates.
func (m *Manager) OnContainersChanged() *eventemitter.EventEmitter[struct{}] {
	return &m.OnChange
}

var _ tasks.BackupPreparer = &Manager{}

// NewManager creates a Docker manager using the given client, config manager, and optional refresher.
func NewManager(client *Client, configMgr *config.ConfigManager, refresher ConfigRefresher) *Manager {
	return &Manager{
		client:             client,
		configMgr:          configMgr,
		refresher:          refresher,
		eventDebounce:      defaultEventDebounce,
		eventBackoffMin:    defaultEventBackoffMin,
		eventBackoffMax:    defaultEventBackoffMax,
		unsupportedBackoff: defaultUnsupportedEvents,
		probeReadable:      ProbeReadable,
		selfDetect:         DetectSelfContainer,
	}
}

func (m *Manager) effectiveEventDebounce() time.Duration {
	if m.eventDebounce > 0 {
		return m.eventDebounce
	}
	return defaultEventDebounce
}

func (m *Manager) effectiveBackoffMin() time.Duration {
	if m.eventBackoffMin > 0 {
		return m.eventBackoffMin
	}
	return defaultEventBackoffMin
}

func (m *Manager) effectiveBackoffMax() time.Duration {
	if m.eventBackoffMax > 0 {
		return m.eventBackoffMax
	}
	return defaultEventBackoffMax
}

func (m *Manager) effectiveUnsupportedBackoff() time.Duration {
	if m.unsupportedBackoff > 0 {
		return m.unsupportedBackoff
	}
	return defaultUnsupportedEvents
}

// Run performs an initial discovery/sync pass at startup and then schedules a debounced poll
// (30s after the first container event) as well as immediate syncs on external config changes.
func (m *Manager) Run(ctx context.Context) {
	_ = m.PollAndSync(ctx)

	var configWatchCh chan struct{}
	if m.configMgr != nil {
		configWatchCh = m.configMgr.OnChange.SubscribeWithCapacity(1)
		defer m.configMgr.OnChange.Unsubscribe(configWatchCh)
	}

	eventCh := make(chan struct{}, 1)
	notifyEvent := func() {
		select {
		case eventCh <- struct{}{}:
		default:
		}
	}

	var wg sync.WaitGroup
	if m.client != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.watchEventsLoop(ctx, notifyEvent)
		}()
	}

	var debounceTimer *time.Timer
	var debounceCh <-chan time.Time
	stopDebounce := func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
			debounceTimer = nil
			debounceCh = nil
		}
	}
	defer func() {
		stopDebounce()
		wg.Wait()
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-eventCh:
			if debounceTimer == nil {
				debounceTimer = time.NewTimer(m.effectiveEventDebounce())
				debounceCh = debounceTimer.C
			}
		case <-debounceCh:
			debounceTimer = nil
			debounceCh = nil
			_ = m.PollAndSync(ctx)
		case <-configWatchCh:
			drainSignalChannel(configWatchCh)
			if m.shouldSkipConfigEvent() {
				continue
			}
			stopDebounce()
			_ = m.PollAndSync(ctx)
		}
	}
}

func (m *Manager) watchEventsLoop(ctx context.Context, notifyEvent func()) {
	backoff := m.effectiveBackoffMin()
	for ctx.Err() == nil {
		err := m.client.WatchContainerEvents(ctx, notifyEvent)
		if ctx.Err() != nil {
			return
		}
		sleepDur := backoff
		if errors.Is(err, ErrEventsUnsupported) {
			sleepDur = m.effectiveUnsupportedBackoff()
		} else if errors.Is(err, io.EOF) {
			// Stream closed cleanly (e.g. daemon restart); coalesce one sync and reset backoff.
			notifyEvent()
			backoff = m.effectiveBackoffMin()
			sleepDur = backoff
		} else {
			backoff = min(backoff*2, m.effectiveBackoffMax())
		}

		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func drainSignalChannel(ch chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func extractDockerPlansDigest(cfg *v1.Config) []*v1.Plan {
	if cfg == nil {
		return nil
	}
	var out []*v1.Plan
	for _, p := range cfg.Plans {
		d := p.GetDocker()
		if d == nil {
			continue
		}
		out = append(out, &v1.Plan{
			Id:     p.Id,
			Paths:  slices.Clone(p.Paths),
			Docker: proto.Clone(d).(*v1.DockerPlanConfig),
		})
	}
	return out
}

func dockerPlanDigestsEqual(a, b []*v1.Plan) bool {
	return slices.EqualFunc(a, b, func(x, y *v1.Plan) bool {
		return proto.Equal(x, y)
	})
}

func (m *Manager) shouldSkipConfigEvent() bool {
	if m.configMgr == nil {
		return false
	}
	cfg, err := m.configMgr.Get()
	if err != nil {
		return false
	}
	cur := extractDockerPlansDigest(cfg)
	m.selfSyncMu.Lock()
	equal := dockerPlanDigestsEqual(cur, m.lastSyncedPlans)
	m.selfSyncMu.Unlock()
	return equal
}

// PollAndSync queries Docker, updates the discovery cache, and synchronizes configured Docker plans if changed.
func (m *Manager) PollAndSync(ctx context.Context) error {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()

	if m.client == nil {
		m.setUnavailable("docker client is not configured")
		return nil
	}

	version, err := m.client.Ping(ctx)
	if err != nil {
		m.setUnavailable(err.Error())
		return nil
	}

	containers, inContainer, mappings, err := m.discoverContainers(ctx)
	if err != nil {
		m.setUnavailable(err.Error())
		return err
	}

	m.logAvailabilityTransition(true, version.Version, "")

	m.cacheMu.Lock()
	m.hasSynced = true
	m.available = true
	m.lastError = ""
	m.serverVersion = version.Version
	m.lastSyncedMs = time.Now().UnixMilli()
	m.containers = containers
	m.selfInContainer = inContainer
	m.selfMappings = mappings
	m.cacheMu.Unlock()
	m.OnChange.Emit(struct{}{})

	if err := m.syncConfiguredPlans(containers); err != nil {
		zap.L().Warn("failed to synchronize docker backup plans", zap.Error(err))
	}

	return nil
}

func (m *Manager) setUnavailable(errMsg string) {
	m.logAvailabilityTransition(false, "", errMsg)
	m.cacheMu.Lock()
	changed := !m.hasSynced || m.available || m.lastError != errMsg
	m.hasSynced = true
	m.available = false
	m.lastError = errMsg
	m.serverVersion = ""
	m.lastSyncedMs = time.Now().UnixMilli()
	m.containers = nil
	m.cacheMu.Unlock()
	if changed {
		m.OnChange.Emit(struct{}{})
	}
}

func (m *Manager) logAvailabilityTransition(available bool, version string, errMsg string) {
	if m.prevAvailable != nil && *m.prevAvailable == available {
		return
	}
	val := available
	m.prevAvailable = &val
	if available {
		zap.L().Info("connected to docker daemon", zap.String("version", version))
	} else {
		zap.L().Debug("docker daemon unavailable", zap.String("reason", errMsg))
	}
}

func (m *Manager) discoverContainers(ctx context.Context) ([]*v1.DockerContainer, bool, []PathMapping, error) {
	summaries, err := m.client.ListContainers(ctx, true)
	if err != nil {
		return nil, false, nil, err
	}

	inspects := make([]ContainerInspect, 0, len(summaries))
	summaryByID := make(map[string]ContainerSummary, len(summaries))
	for _, s := range summaries {
		summaryByID[s.ID] = s
		insp, err := m.client.InspectContainer(ctx, s.ID)
		if err != nil {
			if errors.Is(err, ErrContainerNotFound) {
				continue
			}
			zap.L().Warn("skipping container during docker discovery", zap.String("container", s.ID), zap.Error(err))
			continue
		}
		inspects = append(inspects, *insp)
	}

	inContainer, mappings := m.selfDetect(inspects)

	out := make([]*v1.DockerContainer, 0, len(inspects))
	for _, insp := range inspects {
		summary := summaryByID[insp.ID]
		name := NormalizeContainerName(insp.Name)
		if name == "" && len(summary.Names) > 0 {
			name = NormalizeContainerName(summary.Names[0])
		}
		image := insp.Config.Image
		if image == "" {
			image = summary.Image
		}

		composeProject := insp.Config.Labels["com.docker.compose.project"]
		if composeProject == "" {
			composeProject = summary.Labels["com.docker.compose.project"]
		}
		composeService := insp.Config.Labels["com.docker.compose.service"]
		if composeService == "" {
			composeService = summary.Labels["com.docker.compose.service"]
		}

		mounts := make([]*v1.DockerMount, 0, len(insp.Mounts))
		for _, mp := range insp.Mounts {
			mounts = append(mounts, ClassifyMount(mp, inContainer, mappings, m.probeReadable))
		}
		slices.SortFunc(mounts, func(a, b *v1.DockerMount) int {
			return strings.Compare(a.Destination, b.Destination)
		})

		state := insp.State.Status
		if state == "" {
			state = summary.State
		}

		out = append(out, &v1.DockerContainer{
			Id:             insp.ID,
			Name:           name,
			Image:          image,
			State:          state,
			Status:         summary.Status,
			ComposeProject: composeProject,
			ComposeService: composeService,
			IsDatabase:     IsDatabaseImage(image),
			Mounts:         mounts,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ComposeProject != out[j].ComposeProject {
			if out[i].ComposeProject == "" {
				return false
			}
			if out[j].ComposeProject == "" {
				return true
			}
			return out[i].ComposeProject < out[j].ComposeProject
		}
		return out[i].Name < out[j].Name
	})

	return out, inContainer, mappings, nil
}

func allTargetsEmptyCache(targets []*v1.DockerContainerTarget) bool {
	for _, target := range targets {
		if target != nil && len(target.CachedDirectPaths) > 0 {
			return false
		}
	}
	return true
}

func unionCachedDirectPaths(targets []*v1.DockerContainerTarget) []string {
	seen := make(map[string]bool)
	var paths []string
	for _, target := range targets {
		if target == nil {
			continue
		}
		for _, p := range target.CachedDirectPaths {
			if p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	slices.Sort(paths)
	return paths
}

func (m *Manager) syncConfiguredPlans(containers []*v1.DockerContainer) error {
	if m.configMgr == nil {
		return nil
	}

	byName := make(map[string]*v1.DockerContainer, len(containers))
	for _, c := range containers {
		byName[NormalizeContainerName(c.Name)] = c
	}

	changed := false
	err := m.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		before := proto.Clone(cfg).(*v1.Config)

		for _, plan := range cfg.Plans {
			d := plan.GetDocker()
			if d == nil || len(d.Containers) == 0 {
				continue
			}

			foundCount := 0
			for _, target := range d.Containers {
				if target == nil {
					continue
				}
				name := NormalizeContainerName(target.ContainerName)
				c, ok := byName[name]
				if !ok {
					// Leave missing container targets' CachedDirectPaths intact.
					continue
				}
				foundCount++
				effective := SelectEffectiveMounts(target, c.Mounts)
				target.CachedDirectPaths = collectDirectPaths(effective)
				target.ComposeProject = c.ComposeProject
				target.ComposeService = c.ComposeService
			}

			if foundCount == 0 && allTargetsEmptyCache(d.Containers) {
				// Preserve legacy/existing paths if no containers are currently reachable and caches aren't populated yet.
				continue
			}
			plan.Paths = unionCachedDirectPaths(d.Containers)
		}

		digest := extractDockerPlansDigest(cfg)
		m.selfSyncMu.Lock()
		m.lastSyncedPlans = digest
		m.selfSyncMu.Unlock()

		if proto.Equal(before, cfg) {
			return nil, nil
		}

		cfg.Modno++
		changed = true
		return cfg, nil
	})
	if err != nil {
		return err
	}

	if changed && m.refresher != nil {
		if err := m.refresher.RefreshConfig(); err != nil {
			return fmt.Errorf("refresh orchestrator after docker sync: %w", err)
		}
	}
	return nil
}

func collectDirectPaths(mounts []*v1.DockerMount) []string {
	seen := make(map[string]bool)
	var paths []string
	for _, mt := range mounts {
		if mt.AccessMode == v1.DockerMount_ACCESS_DIRECT && mt.ResolvedPath != "" && !seen[mt.ResolvedPath] {
			seen[mt.ResolvedPath] = true
			paths = append(paths, mt.ResolvedPath)
		}
	}
	slices.Sort(paths)
	return paths
}

// ListContainers returns the current Docker discovery snapshot stamped with any matching plan IDs.
func (m *Manager) ListContainers(ctx context.Context, forceRefresh bool) *v1.ListDockerContainersResponse {
	m.cacheMu.RLock()
	hasSynced := m.hasSynced
	m.cacheMu.RUnlock()

	if forceRefresh || !hasSynced {
		_ = m.PollAndSync(ctx)
	}

	plansByContainer := make(map[string][]string)
	if m.configMgr != nil {
		if cfg, err := m.configMgr.Get(); err == nil {
			for _, p := range cfg.Plans {
				d := p.GetDocker()
				if d == nil {
					continue
				}
				for _, target := range d.Containers {
					if target == nil {
						continue
					}
					name := NormalizeContainerName(target.ContainerName)
					if name == "" {
						continue
					}
					if !slices.Contains(plansByContainer[name], p.Id) {
						plansByContainer[name] = append(plansByContainer[name], p.Id)
					}
				}
			}
		}
	}
	for name := range plansByContainer {
		slices.Sort(plansByContainer[name])
	}

	m.cacheMu.RLock()
	defer m.cacheMu.RUnlock()

	cloned := make([]*v1.DockerContainer, 0, len(m.containers))
	for _, c := range m.containers {
		cc := proto.Clone(c).(*v1.DockerContainer)
		cc.PlanIds = slices.Clone(plansByContainer[NormalizeContainerName(cc.Name)])
		cloned = append(cloned, cc)
	}

	return &v1.ListDockerContainersResponse{
		Available:        m.available,
		Error:            m.lastError,
		ServerVersion:    m.serverVersion,
		Containers:       cloned,
		LastSyncedUnixMs: m.lastSyncedMs,
	}
}

// PrepareBackup resolves directly readable mount paths across all containers in a Docker plan before restic runs.
func (m *Manager) PrepareBackup(ctx context.Context, plan *v1.Plan, _ bool) (*tasks.BackupPreparation, error) {
	if plan == nil || plan.GetDocker() == nil {
		return nil, nil
	}
	if len(plan.Docker.Containers) == 0 {
		return nil, fmt.Errorf("docker plan %q has no configured containers", plan.Id)
	}

	logWriter := logging.WriterFromContext(ctx)
	logf := func(format string, args ...any) {
		msg := fmt.Sprintf("[docker] "+format, args...)
		if logWriter != nil {
			_, _ = fmt.Fprintln(logWriter, msg)
		}
		zap.L().Info(msg, zap.String("plan", plan.Id))
	}

	if m.client == nil {
		return nil, errors.New("docker client is not configured")
	}

	type resolvedTarget struct {
		target  *v1.DockerContainerTarget
		name    string
		inspect ContainerInspect
	}

	var resolved []resolvedTarget
	var missingTargets []*v1.DockerContainerTarget
	var knownInspects []ContainerInspect

	for _, target := range plan.Docker.Containers {
		if target == nil {
			continue
		}
		containerName := NormalizeContainerName(target.ContainerName)
		inspect, err := m.client.InspectContainer(ctx, containerName)
		if err != nil {
			if errors.Is(err, ErrContainerNotFound) {
				missingTargets = append(missingTargets, target)
				logf("warning: container %q not found; falling back to cached direct paths (%d)", containerName, len(target.CachedDirectPaths))
				continue
			}
			return nil, fmt.Errorf("inspect docker container %q: %w", containerName, err)
		}
		resolved = append(resolved, resolvedTarget{
			target:  target,
			name:    containerName,
			inspect: *inspect,
		})
		knownInspects = append(knownInspects, *inspect)
	}

	m.cacheMu.RLock()
	hasSynced := m.hasSynced
	inContainer := m.selfInContainer
	mappings := slices.Clone(m.selfMappings)
	m.cacheMu.RUnlock()

	if !hasSynced {
		inContainer, mappings = m.detectSelfMappingsForBackup(ctx, knownInspects...)
	}

	seenPaths := make(map[string]bool)
	var paths []string
	addPath := func(p string) {
		if p != "" && !seenPaths[p] {
			seenPaths[p] = true
			paths = append(paths, p)
		}
	}

	for _, target := range missingTargets {
		for _, p := range target.CachedDirectPaths {
			addPath(p)
		}
	}

	sawNeedsMount := false
	var warnings []string
	for _, item := range resolved {
		classified := make([]*v1.DockerMount, 0, len(item.inspect.Mounts))
		for _, mp := range item.inspect.Mounts {
			mt := ClassifyMount(mp, inContainer, mappings, m.probeReadable)
			classified = append(classified, mt)
			if mt.AccessMode == v1.DockerMount_ACCESS_NEEDS_MOUNT {
				explicit := slices.Contains(item.target.MountDestinations, mt.Destination)
				wantDest := explicit || (item.target.AutoSyncMounts && isAutoSyncEligibleNeedsMount(mp))
				excluded := slices.Contains(item.target.ExcludedMountDestinations, mt.Destination)
				if wantDest && !excluded {
					sawNeedsMount = true
					logf("warning: mount %s on %q requires direct read access: %s", mt.Destination, item.name, mt.MountHint)
					if mt.MountHint != "" {
						warnings = append(warnings, fmt.Sprintf("Skipped %s:%s — %s", item.name, mt.Destination, mt.MountHint))
					} else {
						warnings = append(warnings, fmt.Sprintf("Skipped %s:%s (not readable)", item.name, mt.Destination))
					}
				}
			}
		}

		effective := SelectEffectiveMounts(item.target, classified)
		if len(effective) == 0 {
			logf("warning: docker container %q matched 0 directly readable mounts", item.name)
			continue
		}

		for _, mt := range effective {
			logf("using direct mount %s from %q -> %s", mt.Destination, item.name, mt.ResolvedPath)
			addPath(mt.ResolvedPath)
		}
	}

	if len(paths) == 0 && len(resolved) == 0 && allTargetsEmptyCache(plan.Docker.Containers) && len(plan.Paths) > 0 {
		logf("no configured containers found; falling back to %d legacy configured direct path(s)", len(plan.Paths))
		return &tasks.BackupPreparation{Paths: slices.Clone(plan.Paths)}, nil
	}

	if len(paths) == 0 {
		if sawNeedsMount {
			return nil, fmt.Errorf("docker plan %q has no directly readable mounts (grant read-only host/volume mount access to Backrest)", plan.Id)
		}
		return nil, fmt.Errorf("docker plan %q matched 0 backupable paths across %d container(s)", plan.Id, len(plan.Docker.Containers))
	}

	return &tasks.BackupPreparation{
		Paths:    paths,
		Warnings: warnings,
	}, nil
}

func (m *Manager) detectSelfMappingsForBackup(ctx context.Context, preinspected ...ContainerInspect) (bool, []PathMapping) {
	if selfID := readSelfContainerID(); selfID != "" {
		for _, insp := range preinspected {
			if insp.ID == selfID || strings.HasPrefix(insp.ID, selfID) {
				return m.selfDetect([]ContainerInspect{insp})
			}
		}
		if insp, err := m.client.InspectContainer(ctx, selfID); err == nil {
			return m.selfDetect([]ContainerInspect{*insp})
		}
	}
	return m.selfDetect(preinspected)
}
