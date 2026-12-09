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
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var ErrRepoNotFound = errors.New("repo not found")

var ErrRepoInitializationFailed = errors.New("repo initialization failed")

var ErrPlanNotFound = errors.New("plan not found")

var ErrOrchestratorStopped = errors.New("orchestrator stopped")

// Orchestrator manages repos and runs their operations. It applies the config
// and wires together the parts that do the work: the scheduler decides what
// runs when, the executor runs tasks, the repo reconciler resolves pending
// repos, and plan pauses hold back scheduled backups.
type Orchestrator struct {
	OpLog                *oplog.OpLog
	OnRuntimeStateChange eventemitter.EventEmitter[struct{}]

	configMgr          *config.ConfigManager
	logStore           *logstore.LogStore
	engines            *repo.EngineRegistry
	backupPathResolver tasks.BackupPathResolver
	hookRegistry       *types.HandlerRegistry
	now                func() time.Time

	sched      *scheduler
	exec       *executor
	reconciler *repoReconciler
	pauses     *planPauses

	// applyMu serializes changes to the schedule: applying a config, resetting
	// after a clock jump, and pausing plans.
	applyMu sync.Mutex

	mu                sync.Mutex // guards config and repoOrchestrators.
	config            *v1.Config
	repoOrchestrators map[string]*repo.RepoOrchestrator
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

// WithClock sets the clock used for scheduling and recording operations.
func WithClock(now func() time.Time) Option {
	return func(o *Orchestrator) {
		o.now = now
	}
}

func NewOrchestrator(resticBin string, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{BinPath: resticBin})
	return NewOrchestratorWithEngines(engines, cfgMgr, log, logStore, opts...)
}

// NewOrchestratorWithEngines creates an Orchestrator backed by the given EngineRegistry.
func NewOrchestratorWithEngines(engines *repo.EngineRegistry, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	if log == nil {
		return nil, errors.New("orchestrator requires an oplog")
	}
	if cfgMgr == nil {
		return nil, errors.New("orchestrator requires a config manager")
	}
	if engines == nil {
		engines = repo.NewEngineRegistry()
	}

	o := &Orchestrator{
		OpLog:        log,
		configMgr:    cfgMgr,
		logStore:     logStore,
		engines:      engines,
		hookRegistry: types.DefaultRegistry(),
		now:          time.Now,
		pauses:       newPlanPauses(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	o.exec = newExecutor(log, logStore, o.now, func(t tasks.Task, op *v1.Operation) tasks.TaskRunner {
		return newTaskRunnerImpl(o, t, op)
	})
	o.sched = newScheduler(o.NewRun, oplogRecorder{log: log, now: o.now}, o.now, o.validTarget)
	o.reconciler = newRepoReconciler(cfgMgr, o.NewRepoOrchestrator, o.onReposResolved)

	reposToUnlock, err := scrubIncompleteOperations(log)
	if err != nil {
		return nil, err
	}

	// Discover GUIDs for existing repos, initialize any pending AutoInitialize
	// repos, and verify pending URI migrations. Unreachable or uninitialized repos
	// stay pending and are retried in the background by the reconciler.
	_, resolved, err := o.reconciler.reconcile(context.Background())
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
	o.unlockRepos(reposToUnlock)
	o.indexSnapshots(resolved)

	zap.L().Info("orchestrator created")
	return o, nil
}

// scrubIncompleteOperations cleans up operations left unfinished by a previous
// run of backrest: pending and cancelled operations are deleted, and those
// that were in progress are marked failed. It returns the repos those were
// running against, which may still be locked.
func scrubIncompleteOperations(log *oplog.OpLog) ([]string, error) {
	startTime := time.Now()
	var incompleteRepos []string
	var incompleteOps []*v1.Operation
	var toDelete []int64

	if err := log.Query(oplog.SelectAll, func(op *v1.Operation) error {
		switch op.Status {
		case v1.OperationStatus_STATUS_PENDING, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, v1.OperationStatus_STATUS_USER_CANCELLED, v1.OperationStatus_STATUS_UNKNOWN:
			toDelete = append(toDelete, op.Id)
		case v1.OperationStatus_STATUS_INPROGRESS:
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

// unlockRepos removes locks that interrupted operations may have left.
func (o *Orchestrator) unlockRepos(repoIDs []string) {
	for _, repoID := range repoIDs {
		r, err := o.GetRepoOrchestrator(repoID)
		if errors.Is(err, ErrRepoNotFound) {
			zap.L().Warn("repo not found for incomplete operation. Possibly just deleted.", zap.String("repo", repoID))
			continue
		}
		if err == nil {
			err = r.Unlock(context.Background())
		}
		if err != nil {
			zap.L().Error("failed to unlock repo", zap.String("repo", repoID), zap.Error(err))
		}
	}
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

// onReposResolved activates repos whose GUIDs the reconciler just recorded.
func (o *Orchestrator) onReposResolved(repos []*v1.Repo) {
	if err := o.RefreshConfig(); err != nil {
		zap.L().Error("orchestrator failed to refresh config after repo reconciliation", zap.Error(err))
	}
	o.indexSnapshots(repos)
}

// indexSnapshots queues indexing of the snapshots of newly active repos.
func (o *Orchestrator) indexSnapshots(repos []*v1.Repo) {
	for _, r := range repos {
		if r == nil || r.Guid == "" {
			continue
		}
		if _, err := o.ScheduleTask(tasks.NewOneoffIndexSnapshotsTask(r, o.now()), tasks.TaskPriorityInteractive+tasks.TaskPriorityIndexSnapshots); err != nil && !errors.Is(err, ErrOrchestratorStopped) {
			zap.L().Warn("failed to schedule snapshot index for reconciled repo", zap.String("repo", r.Id), zap.Error(err))
		}
	}
}

func (o *Orchestrator) applyConfig(cfg *v1.Config) error {
	o.applyMu.Lock()
	prunedPaused, err := o.applyConfigLocked(cfg)
	o.applyMu.Unlock()

	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
	return err
}

// RefreshConfig reloads the latest configuration from ConfigManager and applies
// it to the orchestrator if it differs from the currently applied config.
func (o *Orchestrator) RefreshConfig() error {
	o.applyMu.Lock()
	cfg, err := o.configMgr.Get()
	if err != nil {
		o.applyMu.Unlock()
		return fmt.Errorf("get config: %w", err)
	}
	prunedPaused, err := o.applyConfigLocked(cfg)
	o.applyMu.Unlock()

	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
	return err
}

// applyConfigLocked makes cfg the current config and resets the schedule from
// it. It reports whether any plan pauses were dropped. Caller must hold applyMu.
func (o *Orchestrator) applyConfigLocked(cfg *v1.Config) (bool, error) {
	if cfg == nil {
		return false, errors.New("config is nil")
	}
	cfg = withoutPendingRepos(cfg)
	for _, repo := range cfg.Repos {
		if repo.Guid == "" {
			return false, errors.New("guid is required for all repos")
		}
	}

	o.mu.Lock()
	if o.config != nil && proto.Equal(o.config, cfg) {
		o.mu.Unlock()
		return false, nil
	}
	o.config = proto.Clone(cfg).(*v1.Config)
	o.repoOrchestrators = make(map[string]*repo.RepoOrchestrator)
	o.mu.Unlock()

	prunedPaused := o.pauses.retain(o.now(), func(planID string) bool { return config.FindPlan(cfg, planID) != nil })
	return prunedPaused, o.resetScheduleLocked()
}

// withoutPendingRepos returns a copy of cfg without repos still waiting for
// GUID discovery or auto-initialization, and the plans that use them.
func withoutPendingRepos(cfg *v1.Config) *v1.Config {
	pending := map[string]bool{}
	for _, r := range cfg.Repos {
		if r.Guid == "" {
			pending[r.Id] = true
		}
	}
	if len(pending) == 0 {
		return cfg
	}
	cfg = proto.Clone(cfg).(*v1.Config)
	cfg.Repos = slices.DeleteFunc(cfg.Repos, func(r *v1.Repo) bool { return pending[r.Id] })
	cfg.Plans = slices.DeleteFunc(cfg.Plans, func(p *v1.Plan) bool {
		if pending[p.Repo] {
			zap.L().Warn("skipping plan until its repo is initialized", zap.String("plan", p.Id), zap.String("repo", p.Repo))
			return true
		}
		return false
	})
	return cfg
}

// resetSchedule rebuilds the schedule from the current config, e.g. after the
// system clock jumps.
func (o *Orchestrator) resetSchedule() error {
	o.applyMu.Lock()
	defer o.applyMu.Unlock()
	return o.resetScheduleLocked()
}

// resetScheduleLocked makes the scheduler's jobs match the current config.
// Caller must hold applyMu.
func (o *Orchestrator) resetScheduleLocked() error {
	cfg := o.Config()
	if cfg == nil {
		return nil
	}
	defs, err := o.jobsForConfig(cfg)
	if err != nil {
		return err
	}
	if err := o.sched.setJobs(defs); err != nil {
		return err
	}
	syncMetricSeries(cfg, defs)
	return nil
}

// jobsForConfig returns the recurring tasks for cfg: garbage collection, a
// backup per plan, and prune/check/forget per repo this instance manages.
func (o *Orchestrator) jobsForConfig(cfg *v1.Config) ([]jobDef, error) {
	defs := []jobDef{{
		key:      jobKey{taskType: tasks.TaskTypeCollectGarbage},
		task:     tasks.NewCollectGarbageTask(o.logStore),
		priority: tasks.TaskPriorityDefault,
	}}

	repoByID := map[string]*v1.Repo{}
	for _, repo := range cfg.GetRepos() {
		repoByID[repo.GetId()] = repo
	}
	for _, plan := range cfg.GetPlans() {
		repo := repoByID[plan.Repo]
		if repo == nil {
			return nil, fmt.Errorf("repo %q not found for plan %q", plan.Repo, plan.Id)
		}
		defs = append(defs, jobDef{
			key:      planJobKey(tasks.TaskTypeBackup, plan.GetId()),
			task:     tasks.NewScheduledBackupTask(repo, plan),
			priority: tasks.TaskPriorityDefault,
		})
	}

	for _, repo := range cfg.GetRepos() {
		// Repos managed by a remote instance have prune/check scheduled there.
		if repo.GetOriginInstanceId() != "" {
			continue
		}
		defs = append(defs,
			jobDef{repoJobKey(tasks.TaskTypePrune, repo.GetId()), tasks.NewPruneTask(repo), tasks.TaskPriorityPrune},
			jobDef{repoJobKey(tasks.TaskTypeCheck, repo.GetId()), tasks.NewCheckTask(repo), tasks.TaskPriorityCheck},
			jobDef{repoJobKey(tasks.TaskTypeScheduledForget, repo.GetId()), tasks.NewScheduledForgetTask(repo), tasks.TaskPriorityForget},
		)
	}
	return defs, nil
}

// syncMetricSeries pre-registers metric series at zero for the jobs in defs,
// so the first run after startup is observable by rate()/increase() queries
// (#1341), and drops series for repos and plans no longer in cfg.
func syncMetricSeries(cfg *v1.Config, defs []jobDef) {
	var expected []metric.TaskSeries
	for _, d := range defs {
		repoID, planID := d.task.RepoID(), d.task.PlanID()
		if repoID == "" {
			continue // garbage collection isn't per repo.
		}
		expected = append(expected, metric.TaskSeries{RepoID: repoID, PlanID: planID, TaskType: d.key.taskType})
		if d.key.taskType == tasks.TaskTypeBackup {
			// Each backup is followed by a forget of the plan's snapshots.
			expected = append(expected, metric.TaskSeries{RepoID: repoID, PlanID: planID, TaskType: tasks.TaskTypeForget})
		}
	}
	var repoIDs, planIDs []string
	for _, r := range cfg.GetRepos() {
		repoIDs = append(repoIDs, r.GetId())
	}
	for _, p := range cfg.GetPlans() {
		planIDs = append(planIDs, p.GetId())
	}
	metric.GetRegistry().SyncTaskSeries(repoIDs, planIDs, []string{tasks.PlanForSystemTasks}, expected)
}

// validTarget reports whether the repo and plan t targets still exist in the
// current config.
func (o *Orchestrator) validTarget(t tasks.Task) error {
	o.mu.Lock()
	cfg := o.config
	o.mu.Unlock()
	return validateTaskForConfig(t, cfg)
}

// validateTaskForConfig reports whether the repo and plan t targets exist in
// cfg (and the plan still uses that repo).
func validateTaskForConfig(t tasks.Task, cfg *v1.Config) error {
	if cfg == nil {
		return errors.New("no config")
	}

	repoID := t.RepoID()
	if repoID != "" {
		targetRepo := config.FindRepo(cfg, repoID)
		if targetRepo == nil {
			return fmt.Errorf("%w: %q", ErrRepoNotFound, repoID)
		}
		if taskRepo := t.Repo(); taskRepo != nil && taskRepo.GetGuid() != "" && targetRepo.GetGuid() != "" && taskRepo.GetGuid() != targetRepo.GetGuid() {
			return fmt.Errorf("%w: repo %q guid changed", ErrRepoNotFound, repoID)
		}
	}

	planID := t.PlanID()
	if !tasks.IsUserPlan(planID) || t.PlanOptional() {
		return nil
	}
	plan := config.FindPlan(cfg, planID)
	if plan == nil {
		return fmt.Errorf("%w: %q", ErrPlanNotFound, planID)
	}
	if repoID != "" && plan.Repo != repoID {
		return fmt.Errorf("%w: plan %q repo changed from %q to %q", ErrPlanNotFound, planID, repoID, plan.Repo)
	}
	return nil
}

func (o *Orchestrator) Config() *v1.Config {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.config == nil {
		return nil
	}
	return proto.Clone(o.config).(*v1.Config)
}

func (o *Orchestrator) GetRepoOrchestrator(repoId string) (repoOrch *repo.RepoOrchestrator, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	// Return the cached orchestrator if we have one.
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

	repo := config.FindRepo(o.config, repoID)
	if repo == nil {
		return nil, fmt.Errorf("get repo %q: %w", repoID, ErrRepoNotFound)
	}
	return repo, nil
}

func (o *Orchestrator) GetRepoByGUID(guid string) (*v1.Repo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	repo := config.FindRepoByGUID(o.config, guid)
	if repo == nil {
		return nil, fmt.Errorf("get repo by guid %q: %w", guid, ErrRepoNotFound)
	}
	return repo, nil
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

	if err := o.sched.start(); err != nil {
		zap.L().Error("failed to schedule jobs on start", zap.Error(err))
	}
	defer func() { o.sched.shutdown(ctx.Err()) }()

	// Subscribe with a buffer so notifications emitted while applying an
	// earlier config change are not dropped.
	configCh := o.configMgr.OnChange.SubscribeWithCapacity(1)
	defer o.configMgr.OnChange.Unsubscribe(configCh)
	if err := o.RefreshConfig(); err != nil {
		zap.S().Errorf("orchestrator failed to refresh config on run: %v", err)
	}

	go o.watchConfigChanges(ctx, configCh)
	go o.reconciler.run(ctx)
	go watchClockJumps(ctx, o.now, clockJumpCheckInterval, clockJumpGrace, func() {
		if err := o.resetSchedule(); err != nil {
			zap.S().Errorf("failed to reset schedule after clock jump: %v", err)
		}
	})

	for ctx.Err() == nil {
		r, ok := o.sched.next(ctx)
		if !ok {
			continue
		}
		err := o.exec.run(ctx, r.ScheduledTask, r.retryCount)
		o.sched.done(&r, err)
	}
	zap.L().Info("shutting down orchestrator loop, context cancelled.")
}

// watchConfigChanges applies config updates from the config manager.
func (o *Orchestrator) watchConfigChanges(ctx context.Context, configCh <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-configCh:
			if err := o.RefreshConfig(); err != nil {
				zap.S().Errorf("orchestrator failed to apply config: %v", err)
			}
			o.reconciler.poke()
		}
	}
}

// ScheduleTask schedules a one-off task and returns the scheduled operation's
// ID, or 0 when the task produced no operation or was never scheduled.
func (o *Orchestrator) ScheduleTask(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	return o.sched.submit(t, priority, callbacks...)
}

// NewRun creates t's next run at or after `at`, recording its operation in the
// oplog. It returns tasks.NeverScheduledTask if t has no next run.
func (o *Orchestrator) NewRun(t tasks.Task, at time.Time) (tasks.ScheduledTask, error) {
	next, err := t.Next(at, newTaskRunnerImpl(o, t, nil))
	if err != nil {
		return tasks.NeverScheduledTask, fmt.Errorf("finding run time for task %q: %w", t.Name(), err)
	}
	if next.Eq(tasks.NeverScheduledTask) {
		return tasks.NeverScheduledTask, nil
	}
	next.Task = t

	if next.Op != nil {
		o.mu.Lock()
		instanceID := o.config.GetInstance()
		o.mu.Unlock()

		next.Op.InstanceId = instanceID
		next.Op.PlanId = t.PlanID()
		next.Op.RepoId = t.Repo().GetId()
		next.Op.RepoGuid = t.Repo().GetGuid()
		next.Op.Status = v1.OperationStatus_STATUS_PENDING
		next.Op.UnixTimeStartMs = next.RunAt.UnixMilli()

		if err := o.OpLog.Add(next.Op); err != nil {
			return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
		}
	}
	return next, nil
}

// RunTask runs st now, outside the schedule.
func (o *Orchestrator) RunTask(ctx context.Context, st tasks.ScheduledTask) error {
	return o.exec.run(ctx, st, 0)
}

// CancelOperation cancels the operation with the given ID, whether it is queued
// or running, recording status as its final status.
func (o *Orchestrator) CancelOperation(operationId int64, status v1.OperationStatus) error {
	if found, err := o.sched.cancel(operationId, status); found {
		return err
	}
	o.exec.cancelRunning(operationId, status)
	return nil
}

// PlanPausedUntil returns when planID's pause ends, or the zero time if it
// isn't paused.
func (o *Orchestrator) PlanPausedUntil(planID string) time.Time {
	return o.pauses.pausedUntil(planID, o.now())
}

// RuntimeState returns ephemeral in-memory server state (active plan pauses,
// server wall clock, and timezone metadata).
func (o *Orchestrator) RuntimeState() *v1.RuntimeState {
	now := o.now()
	return BuildRuntimeState(now, o.pauses.snapshot(now))
}

// PausePlan pauses planID's scheduled backups for duration, or clears its
// pause if duration <= 0, and reschedules the plan's backup accordingly.
func (o *Orchestrator) PausePlan(planID string, duration time.Duration) (*v1.RuntimeState, error) {
	o.applyMu.Lock()
	now := o.now()
	if _, err := o.GetPlan(planID); err != nil {
		o.applyMu.Unlock()
		return nil, fmt.Errorf("pause plan %q: %w", planID, ErrPlanNotFound)
	}
	var until time.Time
	if duration > 0 {
		until = now.Add(duration)
	}
	o.pauses.set(planID, until)
	// The backup task consults PlanPausedUntil when computing its next run, so
	// rescheduling the plan's backup job applies the change.
	err := o.sched.rescheduleJob(planJobKey(tasks.TaskTypeBackup, planID), "plan pause updated")
	o.applyMu.Unlock()

	o.OnRuntimeStateChange.Emit(struct{}{})
	return BuildRuntimeState(now, o.pauses.snapshot(now)), err
}
