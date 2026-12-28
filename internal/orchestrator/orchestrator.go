package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/queue"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var ErrRepoNotFound = errors.New("repo not found")
var ErrRepoInitializationFailed = errors.New("repo initialization failed")
var ErrPlanNotFound = errors.New("plan not found")
var ErrOrchestratorStopped = errors.New("orchestrator stopped")

const (
	defaultTaskLogDuration = 14 * 24 * time.Hour
)

// managedTask tracks a config-derived repeating task alongside its live run
// token. When a task is removed from config while an instance is still
// executing, spec.Task is nil (tombstone) until that run finishes.
type managedTask struct {
	spec  managedTaskSpec
	runID uint64 // non-zero iff queued, running, or retrying
	opID  int64  // operation ID associated with the current live runID, if any
}

// activeOp tracks cancellation state for an operation that is queued, in the
// dequeue-to-run window, actively running, or awaiting handleCompletion.
type activeOp struct {
	cancel       context.CancelFunc // nil while queued or in dequeue-to-run window
	cancelStatus v1.OperationStatus // non-zero once cancellation was requested
	fromQueue    bool               // true => removed by handleCompletion; false => removed by RunTask defer
}

// Orchestrator coordinates configuration reloads, repositories, runtime state,
// task scheduling (scheduler.go), and task execution (executor.go).
//
// Lock ordering: configMu -> schedMu -> mu (leaf).
type Orchestrator struct {
	// configMu serializes applyConfig, RefreshConfig, ScheduleDefaultTasks,
	// and SchedulePendingInitialize.
	configMu sync.Mutex

	// schedMu protects queue, managed, managedOrder, activeOps, nextRunID, and
	// stopped. Never held across RunTask execution or callbacks.
	schedMu      sync.Mutex
	queue        *queue.TimePriorityQueue[scheduledEntry]
	managed      map[managedTaskKey]*managedTask
	managedOrder []managedTaskKey // deterministic enqueue order from last buildConfigTasks
	activeOps    map[int64]*activeOp
	nextRunID    uint64
	stopped      bool

	// mu protects config, pendingRepos, repoOrchestrators, and pausedPlans.
	// It is a leaf lock and must not acquire configMu or schedMu.
	mu                sync.Mutex
	config            *v1.Config
	pendingRepos      []*v1.Repo // local pending repos (Guid == "" && OriginInstanceId == "")
	repoOrchestrators map[string]*repo.RepoOrchestrator
	pausedPlans       map[string]time.Time // in-memory planID -> pausedUntil

	configMgr            *config.ConfigManager
	OpLog                *oplog.OpLog
	logStore             *logstore.LogStore
	engines              *repo.EngineRegistry
	backupPathResolver   tasks.BackupPathResolver
	hookRegistry         *types.HandlerRegistry
	OnRuntimeStateChange eventemitter.EventEmitter[struct{}]

	// now for the purpose of testing; used to read the current time.
	now func() time.Time

	initRetryInitialBackoff time.Duration
	initRetryMaxBackoff     time.Duration
}

var _ tasks.TaskExecutor = &Orchestrator{}

// Option configures optional dependencies on an Orchestrator during construction.
type Option func(*Orchestrator)

// WithBackupPathResolver configures an optional BackupPathResolver (e.g. Docker container mount resolution).
func WithBackupPathResolver(r tasks.BackupPathResolver) Option {
	return func(o *Orchestrator) {
		o.backupPathResolver = r
	}
}

// WithHookRegistry configures the hook HandlerRegistry used when executing hooks.
func WithHookRegistry(r *types.HandlerRegistry) Option {
	return func(o *Orchestrator) {
		o.hookRegistry = r
	}
}

func NewOrchestrator(resticBin string, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{BinPath: resticBin})
	return NewOrchestratorWithEngines(engines, cfgMgr, log, logStore, opts...)
}

// NewOrchestratorWithEngines creates an Orchestrator backed by the given EngineRegistry.
func NewOrchestratorWithEngines(engines *repo.EngineRegistry, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	if engines == nil {
		engines = repo.NewEngineRegistry()
	}

	o := &Orchestrator{
		OpLog:                   log,
		configMgr:               cfgMgr,
		logStore:                logStore,
		engines:                 engines,
		hookRegistry:            types.DefaultRegistry(),
		pausedPlans:             make(map[string]time.Time),
		queue:                   queue.NewTimePriorityQueue[scheduledEntry](),
		managed:                 make(map[managedTaskKey]*managedTask),
		activeOps:               make(map[int64]*activeOp),
		initRetryInitialBackoff: tasks.DefaultInitializeRetryBackoff,
		initRetryMaxBackoff:     tasks.DefaultInitializeMaxBackoff,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	// Scrub incomplete operations left over from a prior run.
	var incompleteRepos []string
	var hasEmptyGuidInitOp bool
	if log != nil { // oplog may be nil for testing.
		var err error
		incompleteRepos, hasEmptyGuidInitOp, err = scrubIncompleteOps(log)
		if err != nil {
			return nil, err
		}
	}

	// Apply starting configuration which queues initial tasks, including
	// self-retrying InitializeTasks for any local pending repos (processed
	// asynchronously once Run() starts so startup never blocks on network I/O).
	cfg, err := o.configMgr.Get()
	if err != nil {
		return nil, fmt.Errorf("get config: %w", err)
	}
	if err := o.applyConfig(cfg); err != nil {
		return nil, fmt.Errorf("apply initial config: %w", err)
	}
	if hasEmptyGuidInitOp {
		o.backfillInitializeOpGUID(cfg.GetInstance(), cfg.Repos)
	}
	o.scheduleUnlockForRepos(incompleteRepos)

	zap.L().Info("orchestrator created")
	return o, nil
}

func scrubIncompleteOps(log *oplog.OpLog) ([]string, bool, error) {
	var incompleteRepos []string
	var incompleteOps []*v1.Operation
	var toDelete []int64
	var hasEmptyGuidInitOp bool

	startTime := time.Now()
	zap.S().Info("scrubbing operation log for incomplete operations")

	if err := log.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED || op.Status == v1.OperationStatus_STATUS_USER_CANCELLED || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			toDelete = append(toDelete, op.Id)
			return nil
		}
		if op.RepoGuid == "" && op.GetOperationInitialize() != nil {
			hasEmptyGuidInitOp = true
		}
		if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
			incompleteOps = append(incompleteOps, op)
			if !slices.Contains(incompleteRepos, op.RepoId) {
				incompleteRepos = append(incompleteRepos, op.RepoId)
			}
		}
		return nil
	}); err != nil {
		return nil, false, fmt.Errorf("scan oplog: %w", err)
	}

	for _, op := range incompleteOps {
		op.Status = v1.OperationStatus_STATUS_ERROR
		op.DisplayMessage = "Operation was incomplete when orchestrator was restarted."
		op.UnixTimeEndMs = op.UnixTimeStartMs
		if err := log.Update(op); err != nil {
			return nil, false, fmt.Errorf("update incomplete operation: %w", err)
		}
	}

	if err := log.Delete(toDelete...); err != nil {
		return nil, false, fmt.Errorf("delete incomplete operations: %w", err)
	}

	zap.L().Info("scrubbed operation log for incomplete operations",
		zap.Duration("duration", time.Since(startTime)),
		zap.Int("incomplete_ops", len(incompleteOps)),
		zap.Int("incomplete_repos", len(incompleteRepos)),
		zap.Int("deleted_ops", len(toDelete)))
	return incompleteRepos, hasEmptyGuidInitOp, nil
}

// Engines returns the orchestrator's EngineRegistry.
func (o *Orchestrator) Engines() *repo.EngineRegistry {
	if o == nil {
		return nil
	}
	return o.engines
}

// Capabilities reports the backup engines currently available to this orchestrator.
func (o *Orchestrator) Capabilities() *v1.CapabilitiesResponse {
	return o.engines.Capabilities()
}

// NewRepoOrchestrator constructs a RepoOrchestrator for repoProto using the
// configured engine binary.
func (o *Orchestrator) NewRepoOrchestrator(cfg *v1.Config, repoProto *v1.Repo) (*repo.RepoOrchestrator, error) {
	return o.engines.NewRepoOrchestrator(cfg, repoProto)
}

// scheduleUnlockForRepos queues the unlock ahead of every other task, so that none runs into a stale lock.
func (o *Orchestrator) scheduleUnlockForRepos(repoIDs []string) {
	if o.OpLog == nil || len(repoIDs) == 0 {
		return
	}
	for _, repoID := range repoIDs {
		r, err := o.GetRepo(repoID)
		if err != nil {
			zap.L().Warn("repo not found for incomplete operation. Possibly just deleted.", zap.String("repo", repoID))
			continue
		}
		if repo.EngineFromProto(r) == repo.EngineRustic {
			continue
		}
		if _, err := o.ScheduleTask(tasks.NewOneoffUnlockTask(r, o.curTime()), tasks.TaskPriorityUnlock); err != nil && !errors.Is(err, ErrOrchestratorStopped) {
			zap.L().Error("failed to schedule unlock for repo", zap.String("repo", repoID), zap.Error(err))
		}
	}
}

func (o *Orchestrator) scheduleSnapshotIndexForRepos(repos []*v1.Repo) {
	if o.OpLog == nil || len(repos) == 0 {
		return
	}
	for _, r := range repos {
		if r == nil || isPendingRepo(r) {
			continue
		}
		if _, err := o.ScheduleTask(tasks.NewOneoffIndexSnapshotsTask(r, time.Now()), tasks.TaskPriorityInteractive+tasks.TaskPriorityIndexSnapshots); err != nil && !errors.Is(err, ErrOrchestratorStopped) {
			zap.L().Warn("failed to schedule snapshot index for reconciled repo", zap.String("repo", r.Id), zap.Error(err))
		}
	}
}

func (o *Orchestrator) effectiveConfig() (*v1.Config, error) {
	if cfg := o.Config(); cfg != nil {
		return cfg, nil
	}
	if o.configMgr != nil {
		return o.configMgr.Get()
	}
	return nil, errors.New("config is nil")
}

// backfillInitializeOpGUID attaches the newly active repo GUID to any
// empty-GUID OperationInitialize records for the same (instanceID, repoID).
func (o *Orchestrator) backfillInitializeOpGUID(instanceID string, repos []*v1.Repo) {
	if o.OpLog == nil || len(repos) == 0 {
		return
	}
	guids := make(map[string]string, len(repos))
	for _, r := range repos {
		if r.GetId() != "" && r.GetGuid() != "" {
			guids[r.GetId()] = r.GetGuid()
		}
	}
	if len(guids) == 0 {
		return
	}
	q := oplog.Query{}.SetInstanceID(instanceID).SetRepoGUID("")
	if err := o.OpLog.Transform(q, func(op *v1.Operation) (*v1.Operation, error) {
		if op.GetOperationInitialize() != nil {
			if guid, ok := guids[op.RepoId]; ok {
				op.RepoGuid = guid
				return op, nil
			}
		}
		return nil, nil
	}); err != nil {
		zap.L().Warn("failed to backfill repo guid on initialize operations", zap.Error(err))
	}
}

type repoGUIDChange struct {
	repoID  string
	oldGUID string
	newGUID string
}

// migrateRepoOpGUIDs rewrites historical operations for repos whose GUID
// changed (e.g. migrating a legacy sha256(id) placeholder GUID to the real
// restic GUID) so all operations for (instanceID, repoID) reference newGUID.
func (o *Orchestrator) migrateRepoOpGUIDs(instanceID string, changes []repoGUIDChange) {
	if o.OpLog == nil || len(changes) == 0 {
		return
	}
	for _, ch := range changes {
		if ch.repoID == "" || ch.newGUID == "" || ch.oldGUID == ch.newGUID {
			continue
		}
		migratedCount := 0
		q := oplog.Query{}.SetInstanceID(instanceID).SetRepoID(ch.repoID)
		if err := o.OpLog.Transform(q, func(op *v1.Operation) (*v1.Operation, error) {
			if op.RepoGuid == ch.newGUID {
				return nil, nil
			}
			op.RepoGuid = ch.newGUID
			migratedCount++
			return op, nil
		}); err != nil {
			zap.L().Warn("failed to migrate repo guid in oplog",
				zap.String("repo", ch.repoID),
				zap.String("old_guid", ch.oldGUID),
				zap.String("new_guid", ch.newGUID),
				zap.Error(err))
			continue
		}
		zap.S().Infof("updated GUID for repo %q from %q to %q, migrated %d operations to reference the new GUID", ch.repoID, ch.oldGUID, ch.newGUID, migratedCount)
	}
}

// EnsureRepoInitialized probes r at its configured URI (via `cat config`) and
// returns its repository GUID. If a repository already exists there, no
// OperationInitialize is recorded. If no repository exists (restic.ErrRepoNotFound):
//   - when allowInit is false, it returns the restic.ErrRepoNotFound error;
//   - when allowInit is true, it initializes the repository (recording an
//     OperationInitialize in the oplog when configured) and returns its new GUID.
//     When deleteFailedOp is true and initialization fails, the newly created
//     failed OperationInitialize row is removed from the oplog so failed saves
//     of unsaved repos do not leave orphaned operations behind.
//
// AddRepo calls this on interactive saves/edits to validate credentials and
// URI before writing config.
func (o *Orchestrator) EnsureRepoInitialized(ctx context.Context, r *v1.Repo, allowInit bool, deleteFailedOp bool) (string, error) {
	cfg, err := o.effectiveConfig()
	if err != nil {
		return "", fmt.Errorf("get config: %w", err)
	}
	rorch, err := o.NewRepoOrchestrator(cfg, r)
	if err != nil {
		return "", fmt.Errorf("configure repo %q: %w", r.GetId(), err)
	}

	existsErr := rorch.Exists(ctx)
	if existsErr == nil {
		guid, err := rorch.RepoGUID()
		if err != nil {
			return "", fmt.Errorf("get repo %q guid: %w", r.GetId(), err)
		}
		return guid, nil
	}

	if errors.Is(existsErr, restic.ErrRepoNotFound) {
		if !allowInit {
			return "", existsErr
		}
		return o.initializeRepo(ctx, r, deleteFailedOp)
	}

	return "", existsErr
}

// InitializeRepo initializes repository r, recording an OperationInitialize in the
// oplog when configured, and returns the resulting repository GUID.
func (o *Orchestrator) InitializeRepo(ctx context.Context, r *v1.Repo) (string, error) {
	return o.initializeRepo(ctx, r, false)
}

func (o *Orchestrator) initializeRepo(ctx context.Context, r *v1.Repo, deleteFailedOp bool) (string, error) {
	if o.OpLog != nil {
		st, err := o.CreateUnscheduledTask(tasks.NewOneoffInitializeTask(r, o.curTime()), tasks.TaskPriorityInteractive, o.curTime())
		if err != nil {
			return "", fmt.Errorf("create initialize task for repo %q: %w", r.GetId(), err)
		}
		if err := o.RunTask(ctx, st); err != nil {
			if deleteFailedOp && st.Op != nil && st.Op.GetId() != 0 {
				if delErr := o.OpLog.Delete(st.Op.GetId()); delErr != nil && !errors.Is(delErr, oplog.ErrNotExist) {
					zap.S().Warnf("failed to delete orphaned initialize op %d for repo %q: %v", st.Op.GetId(), r.GetId(), delErr)
				}
				if o.logStore != nil {
					if logErr := o.logStore.DeleteWithParent(st.Op.GetId()); logErr != nil {
						zap.S().Warnf("failed to delete logs for orphaned initialize op %d: %v", st.Op.GetId(), logErr)
					}
				}
			}
			return "", err
		}
		return st.Op.RepoGuid, nil
	}

	cfg, err := o.effectiveConfig()
	if err != nil {
		return "", fmt.Errorf("get config: %w", err)
	}
	rorch, err := o.NewRepoOrchestrator(cfg, r)
	if err != nil {
		return "", fmt.Errorf("configure repo %q: %w", r.GetId(), err)
	}
	if err := rorch.Init(ctx, nil); err != nil {
		return "", fmt.Errorf("initialize repo %q: %w", r.GetId(), err)
	}
	guid, err := rorch.RepoGUID()
	if err != nil {
		return "", fmt.Errorf("get repo %q guid: %w", r.GetId(), err)
	}
	return guid, nil
}

func (o *Orchestrator) curTime() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

func (o *Orchestrator) finishApplyConfig(discarded []discardedTask, prunedPaused bool) {
	notifyDiscardedTasks(discarded)
	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
}

func (o *Orchestrator) applyConfig(cfg *v1.Config) error {
	o.configMu.Lock()
	prunedPaused, discarded, err := o.applyConfigLocked(cfg, false, managedTaskKey{})
	o.configMu.Unlock()

	o.finishApplyConfig(discarded, prunedPaused)
	return err
}

// RefreshConfig reloads the latest configuration from ConfigManager and applies
// it to the orchestrator if it differs from the currently applied config.
func (o *Orchestrator) RefreshConfig() error {
	if o.configMgr == nil {
		return nil
	}

	o.configMu.Lock()
	cfg, err := o.configMgr.Get()
	if err != nil {
		o.configMu.Unlock()
		return fmt.Errorf("get config: %w", err)
	}
	prunedPaused, discarded, err := o.applyConfigLocked(cfg, false, managedTaskKey{})
	o.configMu.Unlock()

	o.finishApplyConfig(discarded, prunedPaused)
	return err
}

// applyConfigLocked validates fullCfg, builds managed task specs before mutating
// state, and atomically commits activeCfg and pendingRepos alongside managed
// task reconciliation. Caller must hold o.configMu.
func (o *Orchestrator) applyConfigLocked(fullCfg *v1.Config, resetClock bool, skipEnqueueKey managedTaskKey) (bool, []discardedTask, error) {
	if fullCfg == nil {
		return false, nil, errors.New("config is nil")
	}
	pendingRepos := localPendingRepos(fullCfg)
	activeCfg := withoutPendingRepos(fullCfg)

	o.mu.Lock()
	unchanged := o.config != nil && proto.Equal(o.config, activeCfg) && reposEqual(o.pendingRepos, pendingRepos)
	o.mu.Unlock()
	if unchanged {
		if !resetClock {
			return false, nil, nil
		}
		return false, nil, o.resyncClock()
	}

	clonedCfg := proto.Clone(activeCfg).(*v1.Config)
	clonedPending := cloneRepos(pendingRepos)
	specs, err := buildConfigTasks(clonedCfg, clonedPending, o.logStore, o.newPendingInitializeTask)
	if err != nil {
		return false, nil, err
	}

	o.schedMu.Lock()
	if o.stopped {
		o.schedMu.Unlock()
		return false, nil, nil
	}

	o.mu.Lock()
	prevCfg := o.config
	var newlyActive []*v1.Repo
	var guidChanged []repoGUIDChange
	if prevCfg != nil {
		for _, r := range clonedCfg.Repos {
			prev := config.FindRepo(prevCfg, r.Id)
			if prev == nil {
				newlyActive = append(newlyActive, r)
			} else if prev.Guid != "" && prev.Guid != r.Guid {
				guidChanged = append(guidChanged, repoGUIDChange{
					repoID:  r.Id,
					oldGUID: prev.Guid,
					newGUID: r.Guid,
				})
			}
		}
	}
	o.config = clonedCfg
	o.pendingRepos = clonedPending
	o.repoOrchestrators = make(map[string]*repo.RepoOrchestrator)
	beforePaused := len(o.pausedPlans)
	o.prunePausedPlansLocked(o.curTime())
	for planID := range o.pausedPlans {
		if config.FindPlan(o.config, planID) == nil {
			delete(o.pausedPlans, planID)
		}
	}
	prunedPaused := len(o.pausedPlans) != beforePaused
	o.mu.Unlock()

	o.migrateRepoOpGUIDs(clonedCfg.GetInstance(), guidChanged)
	o.backfillInitializeOpGUID(clonedCfg.GetInstance(), newlyActive)
	o.reconcileManagedLocked(specs)
	if o.OpLog == nil {
		o.schedMu.Unlock()
		return prunedPaused, nil, nil
	}

	discarded, scheduleErr := o.syncQueueLocked(clonedCfg, clonedPending, resetClock, skipEnqueueKey)
	o.schedMu.Unlock()

	syncMetricSeries(clonedCfg, clonedPending)
	return prunedPaused, discarded, scheduleErr
}

// ScheduleDefaultTasks refreshes the default scheduled task set (collect garbage,
// per-plan backups, per-repo prune/check/forget, and pending repo initialize tasks)
// from the given config, committing cfg atomically if it differs from the currently
// applied config.
func (o *Orchestrator) ScheduleDefaultTasks(cfg *v1.Config) error {
	if cfg == nil {
		return nil
	}
	o.configMu.Lock()
	prunedPaused, discarded, err := o.applyConfigLocked(cfg, true, managedTaskKey{})
	o.configMu.Unlock()

	o.finishApplyConfig(discarded, prunedPaused)
	return err
}

func (o *Orchestrator) rescheduleOnClockJump() error {
	return o.resyncClock()
}

func (o *Orchestrator) GetRepoOrchestrator(repoId string) (*repo.RepoOrchestrator, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if r, ok := o.repoOrchestrators[repoId]; ok {
		return r, nil
	}

	repoProto := config.FindRepo(o.config, repoId)
	if repoProto == nil {
		return nil, fmt.Errorf("get repo %q: %w", repoId, ErrRepoNotFound)
	}

	r, err := o.NewRepoOrchestrator(o.config, repoProto)
	if err != nil {
		return nil, fmt.Errorf("get repo %q: %w", repoId, err)
	}
	o.repoOrchestrators[repoId] = r
	return r, nil
}

func (o *Orchestrator) GetRepo(repoID string) (*v1.Repo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	r := config.FindRepo(o.config, repoID)
	if r == nil {
		return nil, fmt.Errorf("get repo %q: %w", repoID, ErrRepoNotFound)
	}
	return r, nil
}

func (o *Orchestrator) GetRepoByGUID(guid string) (*v1.Repo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	r := config.FindRepoByGUID(o.config, guid)
	if r == nil {
		return nil, fmt.Errorf("get repo by guid %q: %w", guid, ErrRepoNotFound)
	}
	return r, nil
}

func (o *Orchestrator) GetPlan(planID string) (*v1.Plan, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	plan := config.FindPlan(o.config, planID)
	if plan == nil {
		return nil, fmt.Errorf("get plan %q: %w", planID, ErrPlanNotFound)
	}
	return plan, nil
}

// Run is the main orchestration loop. Cancel the context to stop the loop.
func (o *Orchestrator) Run(ctx context.Context) {
	zap.L().Info("starting orchestrator loop")

	o.schedMu.Lock()
	o.stopped = false
	o.schedMu.Unlock()
	defer o.shutdownQueue(ctx)

	// Buffer notifications emitted while applying an earlier config change so
	// they are not dropped.
	configCh := o.configMgr.OnChange.SubscribeWithCapacity(1)
	defer o.configMgr.OnChange.Unsubscribe(configCh)
	if err := o.RefreshConfig(); err != nil {
		zap.S().Errorf("orchestrator failed to refresh config on run: %v", err)
	}

	go o.watchConfigChanges(ctx, configCh)
	go o.watchForClockJumps(ctx)

	o.runLoop(ctx)
}

func (o *Orchestrator) watchConfigChanges(ctx context.Context, configCh <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-configCh:
			if err := o.RefreshConfig(); err != nil {
				zap.S().Errorf("orchestrator failed to apply config: %v", err)
			}
		}
	}
}

func (o *Orchestrator) watchForClockJumps(ctx context.Context) {
	interval := 5 * time.Minute
	grace := 30 * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	lastTickTime := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			deltaMs := lastTickTime.Add(interval).UnixMilli() - time.Now().UnixMilli()
			lastTickTime = time.Now()
			if deltaMs < 0 {
				deltaMs = -deltaMs
			}
			if deltaMs < grace.Milliseconds() {
				continue
			}
			zap.S().Warnf("detected a clock jump, watchdog timer is off from realtime by %dms, rescheduling all tasks", deltaMs)
			if err := o.rescheduleOnClockJump(); err != nil {
				zap.S().Errorf("failed to schedule default tasks: %v", err)
			}
		}
	}
}

func (o *Orchestrator) Config() *v1.Config {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.config == nil {
		return nil
	}
	return proto.Clone(o.config).(*v1.Config)
}

// InstanceID returns the current instance ID without cloning the full config.
func (o *Orchestrator) InstanceID() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.config.GetInstance()
}

// prunePausedPlansLocked deletes expired in-memory plan pauses. Caller must hold o.mu.
func (o *Orchestrator) prunePausedPlansLocked(now time.Time) {
	for id, until := range o.pausedPlans {
		if !until.After(now) {
			delete(o.pausedPlans, id)
		}
	}
}

// PlanPausedUntil returns the active in-memory pause expiration for planID, or
// the zero time if not paused or expired.
func (o *Orchestrator) PlanPausedUntil(planID string) time.Time {
	now := o.curTime()
	o.mu.Lock()
	defer o.mu.Unlock()
	until, ok := o.pausedPlans[planID]
	if !ok || !until.After(now) {
		delete(o.pausedPlans, planID)
		return time.Time{}
	}
	return until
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

// RuntimeState returns ephemeral in-memory server state (active plan pauses,
// server wall clock, and timezone metadata), pruning any expired entries.
func (o *Orchestrator) RuntimeState() *v1.RuntimeState {
	now := o.curTime()
	o.mu.Lock()
	o.prunePausedPlansLocked(now)
	paused := make(map[string]int64, len(o.pausedPlans))
	for id, until := range o.pausedPlans {
		paused[id] = until.UnixMilli()
	}
	o.mu.Unlock()
	return BuildRuntimeState(now, paused)
}

// PausePlan sets or clears an in-memory scheduled-backup pause for planID and
// immediately reschedules that plan's default backup task. Passing duration <= 0
// clears any active pause.
func (o *Orchestrator) PausePlan(planID string, duration time.Duration) (*v1.RuntimeState, error) {
	o.schedMu.Lock()
	now := o.curTime()

	o.mu.Lock()
	if config.FindPlan(o.config, planID) == nil {
		o.mu.Unlock()
		o.schedMu.Unlock()
		return nil, fmt.Errorf("pause plan %q: %w", planID, ErrPlanNotFound)
	}
	if o.pausedPlans == nil {
		o.pausedPlans = make(map[string]time.Time)
	}
	if duration <= 0 {
		delete(o.pausedPlans, planID)
	} else {
		o.pausedPlans[planID] = now.Add(duration)
	}
	o.prunePausedPlansLocked(now)
	states := make(map[string]int64, len(o.pausedPlans))
	for id, until := range o.pausedPlans {
		states[id] = until.UnixMilli()
	}
	o.mu.Unlock()

	discarded, scheduleErr := o.rescheduleManagedLocked(managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: planID})
	o.schedMu.Unlock()

	notifyDiscardedTasks(discarded)
	o.OnRuntimeStateChange.Emit(struct{}{})
	return BuildRuntimeState(now, states), scheduleErr
}
