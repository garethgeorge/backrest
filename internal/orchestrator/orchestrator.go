package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

var ErrRepoNotFound = errors.New("repo not found")
var ErrRepoInitializationFailed = errors.New("repo initialization failed")
var ErrPlanNotFound = errors.New("plan not found")
var ErrOrchestratorStopped = errors.New("orchestrator stopped")

// Orchestrator coordinates configuration state, repository reconciliation,
// task scheduling, and task execution.
type Orchestrator struct {
	configMgr          *config.ConfigManager
	OpLog              *oplog.OpLog
	logStore           *logstore.LogStore
	backupPathResolver tasks.BackupPathResolver
	hookRegistry       *types.HandlerRegistry
	securityPolicy     *security.Policy

	state      *configState
	executor   *taskExecutor
	scheduler  *taskScheduler
	reconciler *repoReconciler

	configApplyMu        sync.Mutex
	OnRuntimeStateChange eventemitter.EventEmitter[struct{}]

	// now for the purpose of testing; used by scheduling and runtime state queries.
	now func() time.Time
}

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

// WithSecurityPolicy configures an optional security Policy enforced during task execution.
func WithSecurityPolicy(p *security.Policy) Option {
	return func(o *Orchestrator) {
		o.securityPolicy = p
	}
}

func NewOrchestrator(resticBin string, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{BinPath: resticBin})
	return NewOrchestratorWithEngines(engines, cfgMgr, log, logStore, opts...)
}

// NewOrchestratorWithEngines creates an Orchestrator backed by the given EngineRegistry.
func NewOrchestratorWithEngines(engines *repo.EngineRegistry, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	o := &Orchestrator{
		OpLog:        log,
		configMgr:    cfgMgr,
		logStore:     logStore,
		hookRegistry: types.DefaultRegistry(),
		state:        newConfigState(engines),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	if o.securityPolicy != nil && engines != nil {
		engines.WithSecurityPolicy(o.securityPolicy)
	}

	o.executor = newTaskExecutor(log, logStore, o.state.InstanceID, func(t tasks.Task, op *v1.Operation) tasks.TaskRunner {
		return newTaskRunnerImpl(o, t, op)
	})
	o.scheduler = newTaskScheduler(o.executor, log, o.curTime)
	o.reconciler = newRepoReconciler(cfgMgr, o.NewRepoOrchestrator, func(newlyActive []*v1.Repo) {
		if refreshErr := o.RefreshConfig(); refreshErr != nil {
			zap.L().Error("orchestrator failed to refresh config after repo reconciliation", zap.Error(refreshErr))
		}
		o.scheduleSnapshotIndexForRepos(newlyActive)
	})

	if log != nil { // oplog may be nil for testing.
		incompleteRepos, err := scrubIncompleteOperations(log)
		if err != nil {
			return nil, err
		}
		if len(incompleteRepos) > 0 {
			defer o.unlockRepos(incompleteRepos)
		}
	}

	// Discover GUIDs for existing repos and auto-initialize pending repos.
	// Unreachable or uninitialized repos stay pending and are retried in the background.
	_, resolvedStartup, err := o.reconciler.Reconcile(context.Background())
	if err != nil {
		zap.L().Error("failed to reconcile some repos on startup, will retry in background", zap.Error(err))
	}

	cfg, err := o.configMgr.Get()
	if err != nil {
		return nil, fmt.Errorf("get config: %w", err)
	}
	if err := o.applyConfig(cfg); err != nil {
		return nil, fmt.Errorf("apply initial config: %w", err)
	}
	o.scheduleSnapshotIndexForRepos(resolvedStartup)

	zap.L().Info("orchestrator created")
	return o, nil
}

func scrubIncompleteOperations(log *oplog.OpLog) ([]string, error) {
	var incompleteRepos []string
	var incompleteOps []*v1.Operation
	var toDelete []int64

	startTime := time.Now()
	zap.S().Info("scrubbing operation log for incomplete operations")

	if err := log.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED || op.Status == v1.OperationStatus_STATUS_USER_CANCELLED || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			toDelete = append(toDelete, op.Id)
		} else if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
			incompleteOps = append(incompleteOps, op)
			if !slices.Contains(incompleteRepos, op.RepoId) {
				incompleteRepos = append(incompleteRepos, op.RepoId)
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("scan oplog: %w", err)
	}

	for _, op := range incompleteOps {
		op.Status = v1.OperationStatus_STATUS_ERROR
		op.DisplayMessage = "Operation was incomplete when orchestrator was restarted."
		op.UnixTimeEndMs = op.UnixTimeStartMs
		if err := log.Update(op); err != nil {
			return nil, fmt.Errorf("update incomplete operation: %w", err)
		}
	}

	if err := log.Delete(toDelete...); err != nil {
		return nil, fmt.Errorf("delete incomplete operations: %w", err)
	}

	zap.L().Info("scrubbed operation log for incomplete operations",
		zap.Duration("duration", time.Since(startTime)),
		zap.Int("incomplete_ops", len(incompleteOps)),
		zap.Int("incomplete_repos", len(incompleteRepos)),
		zap.Int("deleted_ops", len(toDelete)))
	return incompleteRepos, nil
}

func (o *Orchestrator) unlockRepos(repoIDs []string) {
	if o.Config() == nil {
		return
	}
	for _, repoID := range repoIDs {
		r, err := o.GetRepoOrchestrator(repoID)
		if err != nil {
			if errors.Is(err, ErrRepoNotFound) {
				zap.L().Warn("repo not found for incomplete operation. Possibly just deleted.", zap.String("repo", repoID))
				continue
			}
			zap.L().Error("failed to unlock repo", zap.String("repo", repoID), zap.Error(err))
			continue
		}
		if err := r.Unlock(context.Background()); err != nil {
			zap.L().Error("failed to unlock repo", zap.String("repo", repoID), zap.Error(err))
		}
	}
}

func (o *Orchestrator) curTime() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

func (o *Orchestrator) scheduleSnapshotIndexForRepos(repos []*v1.Repo) {
	if o.OpLog == nil || o.scheduler == nil || len(repos) == 0 {
		return
	}
	for _, r := range repos {
		if r == nil || r.Guid == "" {
			continue
		}
		if _, err := o.ScheduleTask(tasks.NewOneoffIndexSnapshotsTask(r, time.Now()), tasks.TaskPriorityInteractive+tasks.TaskPriorityIndexSnapshots); err != nil && !errors.Is(err, ErrOrchestratorStopped) {
			zap.L().Warn("failed to schedule snapshot index for reconciled repo", zap.String("repo", r.Id), zap.Error(err))
		}
	}
}

// Engines returns the orchestrator's EngineRegistry.
func (o *Orchestrator) Engines() *repo.EngineRegistry {
	if o == nil {
		return nil
	}
	return o.state.Engines()
}

// Capabilities reports the backup engines currently available to this orchestrator.
func (o *Orchestrator) Capabilities() *v1.CapabilitiesResponse {
	return o.state.Capabilities()
}

// NewRepoOrchestrator constructs a RepoOrchestrator for repoProto using the
// configured engine binary.
func (o *Orchestrator) NewRepoOrchestrator(cfg *v1.Config, repoProto *v1.Repo) (*repo.RepoOrchestrator, error) {
	return o.state.NewRepoOrchestrator(cfg, repoProto)
}

func (o *Orchestrator) GetRepoOrchestrator(repoId string) (*repo.RepoOrchestrator, error) {
	return o.state.GetRepoOrchestrator(repoId)
}

func (o *Orchestrator) GetRepo(repoID string) (*v1.Repo, error) {
	return o.state.GetRepo(repoID)
}

func (o *Orchestrator) GetRepoByGUID(guid string) (*v1.Repo, error) {
	return o.state.GetRepoByGUID(guid)
}

func (o *Orchestrator) GetPlan(planID string) (*v1.Plan, error) {
	return o.state.GetPlan(planID)
}

func (o *Orchestrator) Config() *v1.Config {
	return o.state.Config()
}

// PlanPausedUntil returns the active in-memory pause expiration for planID, or
// the zero time if not paused or expired.
func (o *Orchestrator) PlanPausedUntil(planID string) time.Time {
	return o.state.PlanPausedUntil(planID, o.curTime())
}

// RuntimeState returns ephemeral in-memory server state (active plan pauses,
// server wall clock, and timezone metadata), pruning any expired entries.
func (o *Orchestrator) RuntimeState() *v1.RuntimeState {
	return o.state.RuntimeState(o.curTime())
}

// PausePlan sets or clears an in-memory scheduled-backup pause for planID and
// immediately reschedules that plan's default backup task. Passing duration <= 0
// clears any active pause.
func (o *Orchestrator) PausePlan(planID string, duration time.Duration) (*v1.RuntimeState, error) {
	o.configApplyMu.Lock()
	state, err := o.state.SetPlanPause(planID, duration, o.curTime())
	if err != nil {
		o.configApplyMu.Unlock()
		return nil, err
	}

	var scheduleErr error
	if o.scheduler != nil {
		scheduleErr = o.scheduler.RescheduleManaged(ManagedKeyBackup(planID))
	}
	o.configApplyMu.Unlock()

	o.OnRuntimeStateChange.Emit(struct{}{})
	return state, scheduleErr
}

func (o *Orchestrator) applyConfig(cfg *v1.Config) error {
	o.configApplyMu.Lock()
	prunedPaused, err := o.applyConfigLocked(cfg)
	o.configApplyMu.Unlock()

	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
	return err
}

// RefreshConfig reloads the latest configuration from ConfigManager and applies
// it to the orchestrator if it differs from the currently applied config.
func (o *Orchestrator) RefreshConfig() error {
	if o.configMgr == nil {
		return nil
	}

	o.configApplyMu.Lock()
	cfg, err := o.configMgr.Get()
	if err != nil {
		o.configApplyMu.Unlock()
		return fmt.Errorf("get config: %w", err)
	}
	prunedPaused, err := o.applyConfigLocked(cfg)
	o.configApplyMu.Unlock()

	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
	return err
}

func (o *Orchestrator) applyConfigLocked(cfg *v1.Config) (bool, error) {
	activeCfg, changed, prunedPaused, err := o.state.Apply(cfg, o.curTime())
	if err != nil || !changed {
		return false, err
	}
	return prunedPaused, o.ScheduleDefaultTasks(activeCfg)
}

// ScheduleDefaultTasks refreshes the default scheduled task set (collect garbage,
// per-plan backups, and per-repo prune/check/forget) from the given config.
// Queued one-off/non-default tasks are preserved when their target repo/plan
// remains valid in the config; discarded tasks have their operations cleaned up
// and any callbacks invoked with a cancellation error.
func (o *Orchestrator) ScheduleDefaultTasks(cfg *v1.Config) error {
	if o.OpLog == nil || cfg == nil || o.scheduler == nil {
		return nil
	}
	specs, err := BuildConfigTasks(cfg, o.logStore)
	if err != nil {
		return err
	}
	if err := o.scheduler.SyncManaged(specs, cfg); err != nil {
		return err
	}
	SyncMetricSeries(cfg)
	return nil
}

func (o *Orchestrator) rescheduleOnClockJump() error {
	o.configApplyMu.Lock()
	defer o.configApplyMu.Unlock()
	if o.state == nil {
		return nil
	}
	return o.ScheduleDefaultTasks(o.state.Config())
}

// ScheduleTask schedules a task for execution and returns the scheduled operation's ID
// (assigned by OpLog.Add inside CreateUnscheduledTask), or 0 when the task produced no
// operation or was never scheduled.
func (o *Orchestrator) ScheduleTask(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	return o.scheduler.Schedule(t, priority, callbacks...)
}

func (o *Orchestrator) CancelOperation(operationId int64, status v1.OperationStatus) error {
	return o.scheduler.CancelOperation(operationId, status)
}

func (o *Orchestrator) CreateUnscheduledTask(t tasks.Task, priority int, curTime time.Time) (tasks.ScheduledTask, error) {
	return o.executor.CreateScheduledTask(t, curTime)
}

func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	return o.executor.Run(parentCtx, st)
}

// Run is the main orchestration loop. Cancel the context to stop the loop.
func (o *Orchestrator) Run(ctx context.Context) {
	zap.L().Info("starting orchestrator loop")

	defer o.scheduler.Shutdown(ctx)

	// Setup config watching with a buffered channel so notifications emitted while
	// applying an earlier config change are not dropped.
	configCh := o.configMgr.OnChange.SubscribeWithCapacity(1)
	defer o.configMgr.OnChange.Unsubscribe(configCh)
	if err := o.RefreshConfig(); err != nil {
		zap.S().Errorf("orchestrator failed to refresh config on run: %v", err)
	}

	go o.watchConfigChanges(ctx, configCh)
	go o.reconciler.Watch(ctx)
	go o.watchForClockJumps(ctx)

	o.scheduler.RunLoop(ctx)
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
			o.reconciler.Trigger()
		}
	}
}

// watchForClockJumps detects system clock jumps and reschedules tasks when detected.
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
