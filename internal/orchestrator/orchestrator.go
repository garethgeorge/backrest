package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/queue"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/google/uuid"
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

// Orchestrator is responsible for managing repos and backups.
type Orchestrator struct {
	mu         sync.Mutex
	scheduleMu sync.Mutex
	// scheduledBackupOps maps default scheduled backup Op IDs (currently queued
	// or actively dequeued/running) to their backupKey. Protected by scheduleMu.
	scheduledBackupOps map[int64]backupKey
	// pendingBackupAfterReset maps backupKey to an active scheduled backup Op ID
	// whose next-backup scheduling was deferred across a queue reset until
	// handleTaskCompletion completes it. Protected by scheduleMu.
	pendingBackupAfterReset map[backupKey]int64
	// activeInitOps maps pending InitializeTask Op IDs (currently queued or
	// actively dequeued/running, both default and ephemeral) to their repoID.
	// Protected by scheduleMu.
	activeInitOps map[int64]string
	// pendingInitAfterReset maps repoID to an active in-flight pending
	// InitializeTask Op ID whose re-evaluation was deferred across a queue reset
	// until handleTaskCompletion completes it. Protected by scheduleMu.
	pendingInitAfterReset map[string]int64
	configMgr             *config.ConfigManager
	config                *v1.Config
	pendingRepos          []*v1.Repo // local pending repos (Guid == "" && OriginInstanceId == ""); protected by mu.
	OpLog                 *oplog.OpLog
	repoOrchestrators     map[string]*repo.RepoOrchestrator
	taskQueue             *queue.TimePriorityQueue[stContainer]
	queueResetGen         uint64 // incremented on each scheduleDefaultTasksLocked; protected by scheduleMu.
	stopped               bool
	logStore              *logstore.LogStore
	engines               *repo.EngineRegistry
	backupPathResolver    tasks.BackupPathResolver
	hookRegistry          *types.HandlerRegistry
	pausedPlans           map[string]time.Time // in-memory planID -> pausedUntil; protected by mu.
	OnRuntimeStateChange  eventemitter.EventEmitter[struct{}]

	taskCancelMu sync.Mutex
	taskCancel   map[int64]context.CancelFunc
	// taskCancelStatus records the terminal status requested via CancelOperation
	// for an operation that was already running (e.g. STATUS_USER_CANCELLED for a
	// user-initiated cancel). It distinguishes deliberate cancellation from
	// instance-shutdown context teardown when the task's error is recorded.
	taskCancelStatus map[int64]v1.OperationStatus

	// now for the purpose of testing; used by Run() to get the current time.
	now func() time.Time

	initRetryInitialBackoff time.Duration
	initRetryMaxBackoff     time.Duration
}

var _ tasks.TaskExecutor = &Orchestrator{}

type backupKey struct {
	instanceID string
	repoGUID   string
	planID     string
}

func backupKeyForOp(op *v1.Operation) backupKey {
	return backupKey{
		instanceID: op.GetInstanceId(),
		repoGUID:   op.GetRepoGuid(),
		planID:     op.GetPlanId(),
	}
}

func (o *Orchestrator) trackScheduledBackupLocked(op *v1.Operation) {
	if op == nil || op.GetId() == 0 {
		return
	}
	if o.scheduledBackupOps == nil {
		o.scheduledBackupOps = make(map[int64]backupKey)
	}
	o.scheduledBackupOps[op.GetId()] = backupKeyForOp(op)
}

func (o *Orchestrator) untrackScheduledBackupLocked(op *v1.Operation) {
	if op == nil || op.GetId() == 0 {
		return
	}
	delete(o.scheduledBackupOps, op.GetId())
}

func (o *Orchestrator) clearPendingBackupAfterResetLocked(op *v1.Operation) bool {
	if op == nil || op.GetId() == 0 {
		return false
	}
	key := backupKeyForOp(op)
	if o.pendingBackupAfterReset[key] != op.GetId() {
		return false
	}
	delete(o.pendingBackupAfterReset, key)
	return true
}

func isPendingInitializeTask(t tasks.Task) bool {
	return t != nil && t.Type() == tasks.TaskTypeInitialize && (t.Repo() == nil || t.Repo().GetGuid() == "")
}

func (o *Orchestrator) trackActiveInitLocked(op *v1.Operation, repoID string) {
	if op == nil || op.GetId() == 0 || repoID == "" {
		return
	}
	if o.activeInitOps == nil {
		o.activeInitOps = make(map[int64]string)
	}
	o.activeInitOps[op.GetId()] = repoID
}

func (o *Orchestrator) untrackActiveInitLocked(op *v1.Operation) {
	if op == nil || op.GetId() == 0 {
		return
	}
	delete(o.activeInitOps, op.GetId())
}

func (o *Orchestrator) clearPendingInitAfterResetLocked(op *v1.Operation) bool {
	if op == nil || op.GetId() == 0 {
		return false
	}
	repoID := op.GetRepoId()
	if o.pendingInitAfterReset[repoID] != op.GetId() {
		return false
	}
	delete(o.pendingInitAfterReset, repoID)
	return true
}

type stContainer struct {
	tasks.ScheduledTask
	priority   int
	isDefault  bool
	retryCount int           // number of times this task has been retried.
	resetGen   uint64        // queueResetGen when scheduled or last preserved across a reset.
	originalOp *v1.Operation // clean pre-attempt-1 snapshot used to reset Op before each retry.
	callbacks  []func(error)
}

type discardedTask struct {
	container stContainer
	err       error
}

func (st stContainer) Eq(other stContainer) bool {
	return st.ScheduledTask.Eq(other.ScheduledTask)
}

func (st stContainer) Less(other stContainer) bool {
	return st.ScheduledTask.Less(other.ScheduledTask)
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

func NewOrchestrator(resticBin string, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{BinPath: resticBin})
	return NewOrchestratorWithEngines(engines, cfgMgr, log, logStore, opts...)
}

// NewOrchestratorWithEngines creates an Orchestrator backed by the given EngineRegistry.
func NewOrchestratorWithEngines(engines *repo.EngineRegistry, cfgMgr *config.ConfigManager, log *oplog.OpLog, logStore *logstore.LogStore, opts ...Option) (*Orchestrator, error) {
	if engines == nil {
		engines = repo.NewEngineRegistry()
	}

	// create the orchestrator.
	o := &Orchestrator{
		OpLog:                   log,
		configMgr:               cfgMgr,
		scheduledBackupOps:      make(map[int64]backupKey),
		pendingBackupAfterReset: make(map[backupKey]int64),
		activeInitOps:           make(map[int64]string),
		pendingInitAfterReset:   make(map[string]int64),
		taskQueue:               queue.NewTimePriorityQueue[stContainer](),
		logStore:                logStore,
		taskCancel:              make(map[int64]context.CancelFunc),
		taskCancelStatus:        make(map[int64]v1.OperationStatus),
		engines:                 engines,
		hookRegistry:            types.DefaultRegistry(),
		pausedPlans:             make(map[string]time.Time),
		initRetryInitialBackoff: tasks.DefaultInitializeRetryBackoff,
		initRetryMaxBackoff:     tasks.DefaultInitializeMaxBackoff,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	// verify the operation log and mark any incomplete operations as failed.
	var incompleteRepos []string
	var hasEmptyGuidInitOp bool
	if log != nil { // oplog may be nil for testing.
		incompleteOps := []*v1.Operation{}
		toDelete := []int64{}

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
	}

	// Apply starting configuration which also queues initial tasks, including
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
		if r == nil || r.Guid == "" {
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

func (o *Orchestrator) newPendingInitializeTask(repo *v1.Repo, allowInit bool) tasks.Task {
	return tasks.NewPendingInitializeTask(
		repo,
		allowInit,
		o.initRetryInitialBackoff,
		o.initRetryMaxBackoff,
		o.onPendingRepoResolved,
	)
}

func (o *Orchestrator) scheduleDefaultInitTaskLocked(pendingRepo *v1.Repo) (int64, error) {
	t := o.newPendingInitializeTask(pendingRepo, pendingRepo.GetAutoInitialize())
	return o.scheduleTaskLocked(t, tasks.TaskPriorityDefault, true)
}

func (o *Orchestrator) onPendingRepoResolved(ctx context.Context, repoID, origURI, guid string) error {
	if o.configMgr == nil {
		return nil
	}

	var committed *v1.Repo
	var alreadyMatched bool
	if err := o.configMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		for _, r := range c.Repos {
			if r.Id != repoID {
				continue
			}
			if r.Guid == "" && r.Uri == origURI {
				r.Guid = guid
				committed = proto.Clone(r).(*v1.Repo)
				c.Modno++
				return c, nil
			}
			if r.Guid == guid && r.Uri == origURI {
				alreadyMatched = true
			}
			return nil, nil
		}
		return nil, nil
	}); err != nil {
		return fmt.Errorf("commit guid for repo %q: %w", repoID, err)
	}

	if committed == nil {
		if alreadyMatched {
			return nil
		}
		return fmt.Errorf("%w: pending repo %q changed or was removed during initialization", tasks.TaskCancelledError{}, repoID)
	}

	zap.L().Info("reconciled repo guid", zap.String("repo", repoID))

	if err := o.RefreshConfig(); err != nil {
		zap.L().Error("orchestrator failed to refresh config after resolving pending repo", zap.String("repo", repoID), zap.Error(err))
	} else {
		o.scheduleSnapshotIndexForRepos([]*v1.Repo{committed})
	}
	return nil
}

// SchedulePendingInitialize refreshes config from ConfigManager, discards any
// queued or in-flight InitializeTask for repo.Id, and enqueues an ephemeral
// (non-default) self-retrying InitializeTask with allowInit=true.
func (o *Orchestrator) SchedulePendingInitialize(repo *v1.Repo) error {
	if repo == nil || repo.GetId() == "" {
		return errors.New("repo is required")
	}
	if repo.GetGuid() != "" {
		return fmt.Errorf("repo %q already has a guid", repo.GetId())
	}
	if repo.GetOriginInstanceId() != "" {
		return fmt.Errorf("cannot initialize remote repo %q", repo.GetId())
	}
	repo = proto.Clone(repo).(*v1.Repo)

	o.scheduleMu.Lock()

	var discarded []discardedTask
	var prunedPaused bool
	if o.configMgr != nil {
		cfg, err := o.configMgr.Get()
		if err != nil {
			o.scheduleMu.Unlock()
			return fmt.Errorf("get config: %w", err)
		}
		discarded, prunedPaused, err = o.applyConfigLocked(cfg, repo.GetId())
		if err != nil {
			o.scheduleMu.Unlock()
			o.finishApplyConfig(discarded, prunedPaused)
			return err
		}
	}

	o.mu.Lock()
	stopped := o.stopped
	currentPending := findRepoByID(o.pendingRepos, repo.GetId())
	if currentPending != nil {
		repo = proto.Clone(currentPending).(*v1.Repo)
	}
	o.mu.Unlock()

	if o.configMgr != nil && currentPending == nil {
		o.scheduleMu.Unlock()
		o.finishApplyConfig(discarded, prunedPaused)
		return nil
	}

	if o.OpLog == nil {
		o.scheduleMu.Unlock()
		o.finishApplyConfig(discarded, prunedPaused)
		return nil
	}
	if stopped {
		o.scheduleMu.Unlock()
		o.finishApplyConfig(discarded, prunedPaused)
		return fmt.Errorf("schedule pending initialize %q: %w", repo.GetId(), ErrOrchestratorStopped)
	}

	var supersededQueued []discardedTask
	o.taskQueue.Filter(func(c *stContainer) bool {
		if isPendingInitializeTask(c.Task) && c.Task.RepoID() == repo.GetId() {
			supersededQueued = append(supersededQueued, discardedTask{
				container: *c,
				err:       fmt.Errorf("%w: superseded by pending initialize task", tasks.TaskCancelledError{}),
			})
			return false
		}
		return true
	})
	for _, d := range supersededQueued {
		o.untrackActiveInitLocked(d.container.Op)
	}
	o.cleanupDiscardedOps(supersededQueued)
	discarded = append(discarded, supersededQueued...)

	// Any remaining activeInitOps entry for repo.Id is currently in-flight
	// (dequeued/running). Untrack it so handleTaskCompletion will neither retry
	// nor reschedule it, and cancel its running context after releasing scheduleMu.
	var supersededInFlight []int64
	for opID, rID := range o.activeInitOps {
		if rID == repo.GetId() {
			supersededInFlight = append(supersededInFlight, opID)
			delete(o.activeInitOps, opID)
		}
	}
	delete(o.pendingInitAfterReset, repo.GetId())

	t := o.newPendingInitializeTask(repo, true)
	_, scheduleErr := o.scheduleTaskLocked(t, tasks.TaskPriorityDefault, false)
	o.scheduleMu.Unlock()

	o.finishApplyConfig(discarded, prunedPaused)
	if len(supersededInFlight) > 0 {
		o.taskCancelMu.Lock()
		for _, opID := range supersededInFlight {
			if cancel, ok := o.taskCancel[opID]; ok {
				o.taskCancelStatus[opID] = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
				cancel()
			}
		}
		o.taskCancelMu.Unlock()
	}

	return scheduleErr
}

func (o *Orchestrator) curTime() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

func (o *Orchestrator) finishApplyConfig(discarded []discardedTask, prunedPaused bool) {
	o.notifyDiscardedTasks(discarded)
	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
}

func (o *Orchestrator) applyConfig(cfg *v1.Config) error {
	o.scheduleMu.Lock()
	discarded, prunedPaused, err := o.applyConfigLocked(cfg, "")
	o.scheduleMu.Unlock()

	o.finishApplyConfig(discarded, prunedPaused)
	return err
}

// RefreshConfig reloads the latest configuration from ConfigManager and applies
// it to the orchestrator if it differs from the currently applied config.
func (o *Orchestrator) RefreshConfig() error {
	if o.configMgr == nil {
		return nil
	}

	o.scheduleMu.Lock()
	cfg, err := o.configMgr.Get()
	if err != nil {
		o.scheduleMu.Unlock()
		return fmt.Errorf("get config: %w", err)
	}
	discarded, prunedPaused, err := o.applyConfigLocked(cfg, "")
	o.scheduleMu.Unlock()

	o.finishApplyConfig(discarded, prunedPaused)
	return err
}

func (o *Orchestrator) applyConfigLocked(fullCfg *v1.Config, skipDefaultInitRepoID string) ([]discardedTask, bool, error) {
	if fullCfg == nil {
		return nil, false, errors.New("config is nil")
	}
	pendingRepos := localPendingRepos(fullCfg)
	activeCfg := withoutPendingRepos(fullCfg)
	for _, repo := range activeCfg.Repos {
		if repo.Guid == "" {
			return nil, false, errors.New("guid is required for all repos")
		}
	}

	o.mu.Lock()
	if o.config != nil && proto.Equal(o.config, activeCfg) && reposEqual(o.pendingRepos, pendingRepos) {
		o.mu.Unlock()
		return nil, false, nil
	}
	prevCfg := o.config
	var newlyActive []*v1.Repo
	var guidChanged []repoGUIDChange
	if prevCfg != nil {
		for _, r := range activeCfg.Repos {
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
	o.config = proto.Clone(activeCfg).(*v1.Config)
	o.pendingRepos = cloneRepos(pendingRepos)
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

	o.migrateRepoOpGUIDs(activeCfg.GetInstance(), guidChanged)
	o.backfillInitializeOpGUID(activeCfg.GetInstance(), newlyActive)
	discarded, err := o.scheduleDefaultTasksLocked(activeCfg, pendingRepos, skipDefaultInitRepoID)
	return discarded, prunedPaused, err
}

// localPendingRepos returns deep clones of local repos in cfg that are still
// waiting for GUID discovery or initialization (empty Guid and empty
// OriginInstanceId).
func localPendingRepos(cfg *v1.Config) []*v1.Repo {
	if cfg == nil {
		return nil
	}
	var pending []*v1.Repo
	for _, r := range cfg.GetRepos() {
		if r.GetGuid() == "" && r.GetOriginInstanceId() == "" {
			pending = append(pending, proto.Clone(r).(*v1.Repo))
		}
	}
	return pending
}

func cloneRepos(repos []*v1.Repo) []*v1.Repo {
	if len(repos) == 0 {
		return nil
	}
	out := make([]*v1.Repo, len(repos))
	for i, r := range repos {
		out[i] = proto.Clone(r).(*v1.Repo)
	}
	return out
}

func reposEqual(a, b []*v1.Repo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !proto.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func findRepoByID(repos []*v1.Repo, repoID string) *v1.Repo {
	for _, r := range repos {
		if r.GetId() == repoID {
			return r
		}
	}
	return nil
}

// withoutPendingRepos returns a copy of cfg without repos still waiting for
// GUID discovery or auto-initialization, and the plans that use them.
func withoutPendingRepos(cfg *v1.Config) *v1.Config {
	if cfg == nil {
		return nil
	}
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

// ScheduleDefaultTasks refreshes the default scheduled task set (collect garbage,
// per-plan backups, per-repo prune/check/forget, and pending repo initialize tasks)
// from the given config. Queued one-off/non-default tasks are preserved when their
// target repo/plan remains valid in the config; discarded tasks have their
// operations cleaned up and any callbacks invoked with a cancellation error.
func (o *Orchestrator) ScheduleDefaultTasks(cfg *v1.Config) error {
	o.scheduleMu.Lock()
	pendingRepos := localPendingRepos(cfg)
	activeCfg := withoutPendingRepos(cfg)
	discarded, err := o.scheduleDefaultTasksLocked(activeCfg, pendingRepos, "")
	o.scheduleMu.Unlock()

	o.notifyDiscardedTasks(discarded)
	return err
}

func (o *Orchestrator) rescheduleOnClockJump() error {
	o.scheduleMu.Lock()
	o.mu.Lock()
	var cfg *v1.Config
	if o.config != nil {
		cfg = proto.Clone(o.config).(*v1.Config)
	}
	pendingRepos := cloneRepos(o.pendingRepos)
	o.mu.Unlock()

	discarded, err := o.scheduleDefaultTasksLocked(cfg, pendingRepos, "")
	o.scheduleMu.Unlock()

	o.notifyDiscardedTasks(discarded)
	return err
}

func (o *Orchestrator) scheduleDefaultTasksLocked(activeCfg *v1.Config, pendingRepos []*v1.Repo, skipDefaultInitRepoID string) ([]discardedTask, error) {
	if o.OpLog == nil || activeCfg == nil {
		return nil, nil
	}

	o.mu.Lock()
	stopped := o.stopped
	o.mu.Unlock()
	if stopped {
		return nil, nil
	}

	zap.L().Info("scheduling default tasks, waiting for task queue reset.")
	o.queueResetGen++

	o.pendingBackupAfterReset = make(map[backupKey]int64)
	o.pendingInitAfterReset = make(map[string]int64)

	preservedInitRepos := make(map[string]bool)
	var discarded []discardedTask
	o.taskQueue.Filter(func(c *stContainer) bool {
		if c.isDefault {
			discarded = append(discarded, discardedTask{
				container: *c,
				err:       fmt.Errorf("%w: task queue reset", tasks.TaskCancelledError{}),
			})
			return false
		}
		if err := validateTaskForConfig(c.Task, activeCfg, pendingRepos); err != nil {
			discarded = append(discarded, discardedTask{
				container: *c,
				err:       fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err),
			})
			return false
		}
		// Refresh resetGen so a preserved one-off task (e.g. if retried later)
		// is not treated as predating this reset by handleTaskCompletion.
		c.resetGen = o.queueResetGen
		if isPendingInitializeTask(c.Task) {
			preservedInitRepos[c.Task.RepoID()] = true
		}
		return true
	})

	for _, d := range discarded {
		o.untrackScheduledBackupLocked(d.container.Op)
		o.untrackActiveInitLocked(d.container.Op)
	}

	o.cleanupDiscardedOps(discarded)

	// Any default scheduled backups still in scheduledBackupOps were already
	// dequeued (awaiting RunTask or actively running) and could not be removed by
	// Filter. Index them by backupKey so we defer rescheduling each plan's next
	// backup until the active run completes, while preserved queued one-off
	// backups never suppress scheduling regular backups.
	activeScheduledBackups := make(map[backupKey]int64, len(o.scheduledBackupOps))
	for opID, key := range o.scheduledBackupOps {
		activeScheduledBackups[key] = opID
	}

	// Any pending InitializeTask still in activeInitOps that was not preserved in
	// the queue was already dequeued (awaiting RunTask or actively running).
	// Index them by repoID so we defer scheduling a default InitializeTask until
	// the active run completes.
	activeInFlightInits := make(map[string]int64, len(o.activeInitOps))
	for opID, repoID := range o.activeInitOps {
		if !preservedInitRepos[repoID] {
			activeInFlightInits[repoID] = opID
		}
	}

	zap.L().Info("reset task queue, scheduling new task set", zap.String("timezone", time.Now().Location().String()))

	// Requeue tasks that are affected by the config change.
	if _, err := o.scheduleTaskLocked(tasks.NewCollectGarbageTask(o.logStore), tasks.TaskPriorityDefault, true); err != nil {
		return discarded, fmt.Errorf("schedule collect garbage task: %w", err)
	}

	var repoByID = map[string]*v1.Repo{}
	for _, repo := range activeCfg.GetRepos() {
		repoByID[repo.GetId()] = repo
	}

	for _, plan := range activeCfg.GetPlans() {
		// Schedule a backup task for the plan
		repo := repoByID[plan.Repo]
		if repo == nil {
			return discarded, fmt.Errorf("repo %q not found for plan %q", plan.Repo, plan.Id)
		}

		key := backupKey{instanceID: activeCfg.GetInstance(), repoGUID: repo.GetGuid(), planID: plan.GetId()}
		if activeID := activeScheduledBackups[key]; activeID != 0 {
			// The queue reset cannot remove a task that has already been dequeued.
			// Let that task finish before scheduling the next backup.
			o.pendingBackupAfterReset[key] = activeID
			continue
		}

		t := tasks.NewScheduledBackupTask(repo, plan)
		if _, err := o.scheduleTaskLocked(t, tasks.TaskPriorityDefault, true); err != nil {
			return discarded, fmt.Errorf("schedule backup task for plan %q: %w", plan.Id, err)
		}
	}

	for _, repo := range activeCfg.GetRepos() {
		// Skip repos managed by a remote instance; the remote instance's
		// orchestrator owns prune/check scheduling for those.
		if repo.GetOriginInstanceId() != "" {
			continue
		}

		// Schedule a prune task for the repo
		t := tasks.NewPruneTask(repo, tasks.PlanForSystemTasks, false)
		if _, err := o.scheduleTaskLocked(t, tasks.TaskPriorityPrune, true); err != nil {
			return discarded, fmt.Errorf("schedule prune task for repo %q: %w", repo.GetId(), err)
		}

		// Schedule a check task for the repo
		t = tasks.NewCheckTask(repo, tasks.PlanForSystemTasks, false)
		if _, err := o.scheduleTaskLocked(t, tasks.TaskPriorityCheck, true); err != nil {
			return discarded, fmt.Errorf("schedule check task for repo %q: %w", repo.GetId(), err)
		}

		// Schedule a scheduled forget task for the repo
		t = tasks.NewScheduledForgetTask(repo, tasks.PlanForSystemTasks, false)
		if _, err := o.scheduleTaskLocked(t, tasks.TaskPriorityForget, true); err != nil {
			return discarded, fmt.Errorf("schedule scheduled forget task for repo %q: %w", repo.GetId(), err)
		}
	}

	for _, pendingRepo := range pendingRepos {
		if pendingRepo.GetOriginInstanceId() != "" {
			continue
		}
		if skipDefaultInitRepoID != "" && pendingRepo.GetId() == skipDefaultInitRepoID {
			continue
		}
		if preservedInitRepos[pendingRepo.GetId()] {
			continue
		}
		if activeID := activeInFlightInits[pendingRepo.GetId()]; activeID != 0 {
			o.pendingInitAfterReset[pendingRepo.GetId()] = activeID
			continue
		}
		if _, err := o.scheduleDefaultInitTaskLocked(pendingRepo); err != nil {
			return discarded, fmt.Errorf("schedule initialize task for repo %q: %w", pendingRepo.GetId(), err)
		}
	}

	syncMetricSeries(activeCfg, pendingRepos)

	return discarded, nil
}

// syncMetricSeries pre-registers metric series at zero for the tasks backrest
// schedules automatically, so the first run after startup is observable by
// rate()/increase() queries (#1341), and drops series for removed repos/plans.
func syncMetricSeries(activeCfg *v1.Config, pendingRepos []*v1.Repo) {
	var repoIDs, planIDs []string
	var expected []metric.TaskSeries
	for _, plan := range activeCfg.GetPlans() {
		planIDs = append(planIDs, plan.GetId())
		for _, taskType := range []string{tasks.TaskTypeBackup, tasks.TaskTypeForget} {
			expected = append(expected, metric.TaskSeries{RepoID: plan.GetRepo(), PlanID: plan.GetId(), TaskType: taskType})
		}
	}
	for _, repo := range activeCfg.GetRepos() {
		repoIDs = append(repoIDs, repo.GetId())
		if repo.GetOriginInstanceId() != "" {
			continue // prune/check/forget are scheduled by the origin instance.
		}
		for _, taskType := range []string{tasks.TaskTypePrune, tasks.TaskTypeCheck, tasks.TaskTypeScheduledForget} {
			expected = append(expected, metric.TaskSeries{RepoID: repo.GetId(), PlanID: tasks.PlanForSystemTasks, TaskType: taskType})
		}
	}
	for _, repo := range pendingRepos {
		repoIDs = append(repoIDs, repo.GetId())
		if repo.GetOriginInstanceId() != "" {
			continue
		}
		expected = append(expected, metric.TaskSeries{RepoID: repo.GetId(), PlanID: tasks.PlanForSystemTasks, TaskType: tasks.TaskTypeInitialize})
	}
	metric.GetRegistry().SyncTaskSeries(repoIDs, planIDs, []string{tasks.PlanForSystemTasks}, expected)
}

func (o *Orchestrator) notifyDiscardedTasks(discarded []discardedTask) {
	for _, d := range discarded {
		for _, cb := range d.container.callbacks {
			go cb(d.err)
		}
	}
}

func (o *Orchestrator) cleanupDiscardedOps(discarded []discardedTask) {
	if o.OpLog == nil || len(discarded) == 0 {
		return
	}
	var defaultOpIDs []int64
	nowMs := time.Now().UnixMilli()
	for _, d := range discarded {
		op := d.container.Op
		if op == nil || op.GetId() == 0 {
			continue
		}
		if d.container.isDefault {
			defaultOpIDs = append(defaultOpIDs, op.GetId())
			continue
		}
		op.Status = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
		op.UnixTimeEndMs = nowMs
		if op.DisplayMessage != "" {
			op.DisplayMessage = d.err.Error() + "\n\n" + op.DisplayMessage
		} else {
			op.DisplayMessage = d.err.Error()
		}
		if err := o.OpLog.Update(op); err != nil && !errors.Is(err, oplog.ErrNotExist) {
			zap.S().Warnf("failed to mark cancelled task %d in oplog: %v", op.GetId(), err)
		}
	}
	if len(defaultOpIDs) > 0 {
		if err := o.OpLog.Delete(defaultOpIDs...); err != nil {
			zap.S().Warnf("failed to delete cancelled tasks from oplog: %v", err)
		}
	}
}

func validateTaskForConfig(t tasks.Task, activeCfg *v1.Config, pendingRepos []*v1.Repo) error {
	if t == nil {
		return errors.New("nil task")
	}
	if activeCfg == nil {
		return errors.New("nil config")
	}

	repoID := t.RepoID()
	if isPendingInitializeTask(t) {
		pendingRepo := findRepoByID(pendingRepos, repoID)
		if pendingRepo == nil {
			return fmt.Errorf("%w: pending repo %q", ErrRepoNotFound, repoID)
		}
		if !proto.Equal(t.Repo(), pendingRepo) {
			return fmt.Errorf("%w: pending repo %q configuration changed", ErrRepoNotFound, repoID)
		}
		return nil
	}

	if repoID != "" {
		targetRepo := config.FindRepo(activeCfg, repoID)
		if targetRepo == nil {
			return fmt.Errorf("%w: %q", ErrRepoNotFound, repoID)
		}
		if taskRepo := t.Repo(); taskRepo != nil && taskRepo.GetGuid() != "" && targetRepo.GetGuid() != "" && taskRepo.GetGuid() != targetRepo.GetGuid() {
			return fmt.Errorf("%w: repo %q guid changed", ErrRepoNotFound, repoID)
		}
	}

	planID := t.PlanID()
	if planID != "" && planID != tasks.PlanForSystemTasks && planID != tasks.PlanForUnassociatedOperations {
		// restore and forget_snapshot only operate on an existing snapshot in the repo;
		// they do not require the snapshot's historical plan to remain in config.
		switch t.Type() {
		case tasks.TaskTypeRestore, tasks.TaskTypeForgetSnapshot:
		default:
			plan := config.FindPlan(activeCfg, planID)
			if plan == nil {
				return fmt.Errorf("%w: %q", ErrPlanNotFound, planID)
			}
			if repoID != "" && plan.Repo != repoID {
				return fmt.Errorf("%w: plan %q repo changed from %q to %q", ErrPlanNotFound, planID, repoID, plan.Repo)
			}
		}
	}

	return nil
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

func (o *Orchestrator) CancelOperation(operationId int64, status v1.OperationStatus) error {
	o.scheduleMu.Lock()
	t, removed := o.taskQueue.RemoveFunc(func(c stContainer) bool {
		return c.Op != nil && c.Op.GetId() == operationId
	})
	if !removed {
		o.scheduleMu.Unlock()
		// The operation is not queued; if it is currently running, cancel its
		// context. Record the requested terminal status before cancelling so that
		// the completion path (updateOperationStatus) can distinguish this
		// deliberate cancellation from an instance-shutdown context teardown.
		o.taskCancelMu.Lock()
		if cancel, ok := o.taskCancel[operationId]; ok {
			o.taskCancelStatus[operationId] = status
			cancel()
		}
		o.taskCancelMu.Unlock()
		return nil
	}

	o.untrackScheduledBackupLocked(t.Op)
	o.clearPendingBackupAfterResetLocked(t.Op)
	o.untrackActiveInitLocked(t.Op)
	o.clearPendingInitAfterResetLocked(t.Op)

	cancelErr := fmt.Errorf("%w: operation cancelled with status %v", tasks.TaskCancelledError{}, status)
	if t.Op != nil && o.OpLog != nil {
		t.Op.Status = status
		t.Op.UnixTimeEndMs = time.Now().UnixMilli()
		if err := o.OpLog.Update(t.Op); err != nil {
			o.scheduleMu.Unlock()
			o.notifyDiscardedTasks([]discardedTask{{container: t, err: cancelErr}})
			return fmt.Errorf("cancel operation: update cancelled operation: %w", err)
		}
	}

	var rescheduleErr error
	o.mu.Lock()
	stopped := o.stopped
	o.mu.Unlock()
	if !stopped {
		if st, err := o.CreateUnscheduledTask(t.Task, t.priority, t.RunAt); err != nil {
			rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
		} else if !st.Eq(tasks.NeverScheduledTask) {
			o.taskQueue.Enqueue(st.RunAt, t.priority, stContainer{
				ScheduledTask: st,
				priority:      t.priority,
				isDefault:     t.isDefault,
				resetGen:      o.queueResetGen,
			})
			if t.isDefault && t.Task != nil && t.Task.Type() == tasks.TaskTypeBackup {
				o.trackScheduledBackupLocked(st.Op)
			}
		}
	}
	o.scheduleMu.Unlock()

	o.notifyDiscardedTasks([]discardedTask{{container: t, err: cancelErr}})
	return rescheduleErr
}

// Run is the main orchestration loop. Cancel the context to stop the loop.
func (o *Orchestrator) Run(ctx context.Context) {
	zap.L().Info("starting orchestrator loop")

	o.scheduleMu.Lock()
	o.mu.Lock()
	o.stopped = false
	o.mu.Unlock()
	o.scheduleMu.Unlock()

	defer o.shutdownQueue(ctx)

	// Setup config watching with a buffered channel so notifications emitted while
	// applying an earlier config change are not dropped.
	configCh := o.configMgr.OnChange.SubscribeWithCapacity(1)
	defer o.configMgr.OnChange.Unsubscribe(configCh)
	if err := o.RefreshConfig(); err != nil {
		zap.S().Errorf("orchestrator failed to refresh config on run: %v", err)
	}

	// Start the config watcher goroutine
	go o.watchConfigChanges(ctx, configCh)

	// Start the clock jump detector goroutine
	go o.watchForClockJumps(ctx)

	// Main task processing loop
	for {
		if ctx.Err() != nil {
			zap.L().Info("shutting down orchestrator loop, context cancelled.")
			break
		}

		t := o.taskQueue.Dequeue(ctx)
		if t.Task == nil {
			continue
		}

		// Capture the clean pre-attempt-1 operation snapshot once so retries can reset from it.
		if t.retryCount == 0 && t.originalOp == nil && t.Op != nil {
			t.originalOp = proto.Clone(t.Op).(*v1.Operation)
		}
		o.prepareOperationForRetry(&t)

		// Execute the task
		err := o.runTask(ctx, t.ScheduledTask, isPendingInitializeTask(t.Task))

		// Handle task completion, including potential retry
		if o.handleTaskCompletion(&t, err) {
			continue // Skip callbacks for retried tasks
		}

		// Execute callbacks
		for _, cb := range t.callbacks {
			go cb(err)
		}
	}
}

func (o *Orchestrator) shutdownQueue(ctx context.Context) {
	o.scheduleMu.Lock()
	o.mu.Lock()
	o.stopped = true
	o.mu.Unlock()
	removedTasks := o.taskQueue.Reset()
	for _, t := range removedTasks {
		o.untrackScheduledBackupLocked(t.Op)
		o.untrackActiveInitLocked(t.Op)
	}
	o.pendingBackupAfterReset = nil
	o.pendingInitAfterReset = nil
	o.scheduleMu.Unlock()

	if len(removedTasks) == 0 {
		return
	}

	cause := ctx.Err()
	if cause == nil {
		cause = context.Canceled
	}
	cancelErr := fmt.Errorf("%w: %w: %w", tasks.TaskCancelledError{}, ErrOrchestratorStopped, cause)
	discarded := make([]discardedTask, 0, len(removedTasks))
	for _, t := range removedTasks {
		if t.Task == nil {
			continue
		}
		discarded = append(discarded, discardedTask{
			container: t,
			err:       cancelErr,
		})
	}
	o.cleanupDiscardedOps(discarded)
	o.notifyDiscardedTasks(discarded)
}

// watchConfigChanges handles configuration updates from the config manager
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

// watchForClockJumps detects system clock jumps and reschedules tasks when detected
func (o *Orchestrator) watchForClockJumps(ctx context.Context) {
	// Watchdog timer to detect clock jumps and reschedule all tasks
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

// prepareOperationForRetry resets a retried task's operation to its pre-attempt-1
// snapshot, cleans up superseded logs and previous hook executions, and updates its
// display message before the next attempt runs.
func (o *Orchestrator) prepareOperationForRetry(t *stContainer) {
	if t.Op == nil || t.retryCount == 0 {
		return
	}

	if t.originalOp != nil {
		prevID := t.Op.GetId()
		prevFlowID := t.Op.GetFlowId()
		t.Op = proto.Clone(t.originalOp).(*v1.Operation)
		if t.Op.Id == 0 && prevID != 0 {
			t.Op.Id = prevID
		}
		if t.Op.FlowId == 0 && prevFlowID != 0 {
			t.Op.FlowId = prevFlowID
		}
	}

	if o.logStore != nil && t.Op.GetId() != 0 {
		if err := o.logStore.DeleteWithParent(t.Op.Id); err != nil {
			zap.L().Warn("failed to delete superseded logs for retried operation", zap.Int64("op_id", t.Op.Id), zap.Error(err))
		}
	}

	t.Op.DisplayMessage = fmt.Sprintf("running after %d retries", t.retryCount)

	// Delete any previous hook executions for this operation in case this is a retry
	if o.OpLog != nil && t.Op.GetId() != 0 {
		prevHookExecutionIDs := []int64{}
		if err := o.OpLog.Query(oplog.Query{FlowID: &t.Op.FlowId}, func(op *v1.Operation) error {
			if hookOp, ok := op.Op.(*v1.Operation_OperationRunHook); ok && hookOp.OperationRunHook.GetParentOp() == t.Op.Id {
				prevHookExecutionIDs = append(prevHookExecutionIDs, op.Id)
			}
			return nil
		}); err != nil {
			zap.L().Error("failed to collect previous hook execution IDs", zap.Error(err))
		}

		if len(prevHookExecutionIDs) > 0 {
			zap.S().Debugf("deleting previous hook execution IDs: %v", prevHookExecutionIDs)
			if err := o.OpLog.Delete(prevHookExecutionIDs...); err != nil {
				zap.L().Error("failed to delete previous hook execution IDs", zap.Error(err))
			}
		}
	}
}

// handleTaskCompletion processes task completion, handling retry logic or rescheduling as needed.
// Returns true if the task was requeued for retry.
func (o *Orchestrator) handleTaskCompletion(t *stContainer, err error) bool {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()

	o.mu.Lock()
	cfg := o.config
	pendingRepos := o.pendingRepos
	stopped := o.stopped
	o.mu.Unlock()

	wasReset := t.resetGen != o.queueResetGen
	isInit := isPendingInitializeTask(t.Task)
	initAuthoritative := !isInit || t.Op == nil || t.Op.GetId() == 0 || o.activeInitOps[t.Op.GetId()] == t.Task.RepoID()

	// Handle task retry logic if needed
	var retryErr *tasks.TaskRetryError
	if errors.As(err, &retryErr) {
		canRetry := !stopped && !wasReset && initAuthoritative
		if !canRetry && !stopped && initAuthoritative && o.OpLog != nil {
			if !t.isDefault {
				canRetry = validateTaskForConfig(t.Task, cfg, pendingRepos) == nil
			} else if isInit && t.Op != nil && t.Op.GetId() != 0 &&
				o.pendingInitAfterReset[t.Task.RepoID()] == t.Op.GetId() &&
				validateTaskForConfig(t.Task, cfg, pendingRepos) == nil {
				canRetry = true
			} else if !isInit && t.Op != nil && t.Op.GetId() != 0 &&
				o.pendingBackupAfterReset[backupKeyForOp(t.Op)] == t.Op.GetId() &&
				validateTaskForConfig(t.Task, cfg, pendingRepos) == nil {
				canRetry = true
			}
		}
		if canRetry {
			if isInit {
				o.clearPendingInitAfterResetLocked(t.Op)
				t.resetGen = o.queueResetGen
			}
			o.retryTaskLocked(t, retryErr)
			return true // Skip callbacks for retried tasks
		}
		// updateOperationStatus optimistically set Status=STATUS_PENDING for
		// TaskRetryError; since this task will not be retried, finalize it to a
		// terminal status so it never remains stuck as a zombie pending op.
		if t.Op != nil && t.Op.GetId() != 0 && t.Op.Status == v1.OperationStatus_STATUS_PENDING && o.OpLog != nil {
			t.Op.Status = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
			t.Op.UnixTimeEndMs = time.Now().UnixMilli()
			if updateErr := o.OpLog.Update(t.Op); updateErr != nil && !errors.Is(updateErr, oplog.ErrNotExist) {
				zap.S().Warnf("failed to finalize non-retried pending op %d in oplog: %v", t.Op.GetId(), updateErr)
			}
		}
		// Do not clear pendingBackupAfterReset / pendingInitAfterReset or return
		// early here: if a deferred active task cannot retry under its stale task
		// (e.g., repo renamed or pending repo config changed), fall through so the
		// deferred reschedule below schedules it from the current config.
	}

	o.untrackScheduledBackupLocked(t.Op)
	if isInit {
		if initAuthoritative {
			o.untrackActiveInitLocked(t.Op)
		}
		if o.clearPendingInitAfterResetLocked(t.Op) {
			if !stopped {
				if pendingRepo := findRepoByID(pendingRepos, t.Task.RepoID()); pendingRepo != nil {
					userCancelled := t.Op != nil && t.Op.Status == v1.OperationStatus_STATUS_USER_CANCELLED
					configChanged := validateTaskForConfig(t.Task, cfg, pendingRepos) != nil
					if configChanged || !userCancelled {
						if _, scheduleErr := o.scheduleDefaultInitTaskLocked(pendingRepo); scheduleErr != nil && !errors.Is(scheduleErr, ErrOrchestratorStopped) {
							zap.L().Error("reschedule initialize task after queue reset", zap.String("repo", pendingRepo.GetId()), zap.Error(scheduleErr))
						}
					}
				}
			}
			return false
		}
		if !initAuthoritative {
			return false
		}
	}

	// If a queue reset deferred rescheduling this active scheduled backup,
	// reschedule from the current config (unless stopped or plan/repo removed).
	if t.isDefault && t.Task != nil && t.Task.Type() == tasks.TaskTypeBackup && o.clearPendingBackupAfterResetLocked(t.Op) {
		if !stopped && cfg != nil {
			key := backupKeyForOp(t.Op)
			if plan := config.FindPlan(cfg, key.planID); plan != nil {
				if repo := config.FindRepo(cfg, plan.Repo); repo != nil && repo.GetGuid() == key.repoGUID {
					if _, scheduleErr := o.scheduleTaskLocked(tasks.NewScheduledBackupTask(repo, plan), tasks.TaskPriorityDefault, true); scheduleErr != nil && !errors.Is(scheduleErr, ErrOrchestratorStopped) {
						zap.L().Error("reschedule backup after queue reset", zap.String("plan", key.planID), zap.Error(scheduleErr))
					}
				}
			}
		}
		return false
	}

	if stopped {
		return false
	}

	// Check if the queue was reset since the task was scheduled.
	if wasReset {
		zap.L().Debug("task was created before last queue reset, skipping reschedule", zap.String("task", t.Task.Name()))
		return false
	}

	// Regular rescheduling
	if _, e := o.scheduleTaskLocked(t.Task, t.priority, t.isDefault); e != nil && !errors.Is(e, ErrOrchestratorStopped) {
		zap.L().Error("reschedule task", zap.String("task", t.Task.Name()), zap.Error(e))
	}

	return false
}

// retryTaskLocked sets up a task for retry with backoff. Must be called with o.scheduleMu held.
func (o *Orchestrator) retryTaskLocked(t *stContainer, retryErr *tasks.TaskRetryError) {
	t.retryCount++
	delay := retryErr.Backoff(t.retryCount)
	t.RunAt = time.Now().Add(delay)

	// Update operation in place so the last failed attempt's fields (Logref, payload
	// OutputLogref, etc.) remain inspectable during the backoff window; the op is reset
	// from t.originalOp in prepareOperationForRetry right before the next attempt runs.
	if t.Op != nil {
		t.Op.Status = v1.OperationStatus_STATUS_PENDING
		t.Op.UnixTimeStartMs = t.RunAt.UnixMilli()
		t.Op.UnixTimeEndMs = 0
		if retryErr.Err != nil {
			t.Op.DisplayMessage = fmt.Sprintf("%s\n\nwaiting for retry (attempt %d), next retry in %v", retryErr.Err.Error(), t.retryCount, delay)
		} else {
			t.Op.DisplayMessage = fmt.Sprintf("waiting for retry, current backoff delay: %v", delay)
		}
		if o.OpLog != nil {
			if err := o.OpLog.Update(t.Op); err != nil {
				zap.S().Errorf("failed to update operation in oplog: %v", err)
			}
		}
	}

	// Enqueue the task for retry
	o.taskQueue.Enqueue(t.RunAt, t.priority, *t)

	zap.L().Info("retrying task",
		zap.String("task", t.Task.Name()),
		zap.String("runAt", t.RunAt.Format(time.RFC3339)),
		zap.Duration("delay", delay))
}

func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	return o.runTask(parentCtx, st, false)
}

func (o *Orchestrator) runTask(parentCtx context.Context, st tasks.ScheduledTask, checkActiveInit bool) error {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	op := st.Op

	// Set up context, logging, and cancellation.
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var logWriter io.WriteCloser
	if op != nil {
		// Register the cancellation function so the operation can be cancelled.
		o.taskCancelMu.Lock()
		o.taskCancel[op.Id] = cancel
		o.taskCancelMu.Unlock()

		// Close the narrow window where SchedulePendingInitialize superseded this
		// init op after Dequeue but before taskCancel registration.
		if checkActiveInit && op.Id != 0 {
			o.scheduleMu.Lock()
			stillActive := o.activeInitOps[op.Id] == st.Task.RepoID()
			o.scheduleMu.Unlock()
			if !stillActive {
				o.taskCancelMu.Lock()
				o.taskCancelStatus[op.Id] = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
				cancel()
				o.taskCancelMu.Unlock()
			}
		}

		// Set up a live log writer for the operation.
		var err error
		if o.logStore != nil {
			logID := "t-" + uuid.New().String()
			logWriter, err = o.logStore.Create(logID, op.Id, defaultTaskLogDuration)
			if err != nil {
				zap.S().Errorf("failed to create live log writer: %v", err)
			}
			op.Logref = logID
			ctx = logging.ContextWithWriter(ctx, logWriter)
		} else {
			ctx = logging.ContextWithWriter(ctx, io.Discard)
		}

		// Update operation status and log reference, then record it in the oplog.
		op.UnixTimeStartMs = time.Now().UnixMilli()
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
		if op.Id != 0 {
			err = o.OpLog.Update(op)
		} else {
			err = o.OpLog.Add(op)
		}
		if err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	} else {
		// If no operation is provided, discard logs.
		ctx = logging.ContextWithWriter(ctx, io.Discard)
	}

	// Clean up cancellation registration and the log writer on all return paths.
	defer func() {
		if op != nil {
			o.taskCancelMu.Lock()
			delete(o.taskCancel, op.Id)
			delete(o.taskCancelStatus, op.Id)
			o.taskCancelMu.Unlock()
		}
		if logWriter != nil {
			if err := logWriter.Close(); err != nil {
				zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
			}
		}
	}()

	// Run the task and record metrics.
	err := o.executeTask(ctx, st)

	// Update operation status based on execution result.
	if op != nil {
		o.updateOperationStatus(ctx, op, err)
	}

	return err
}

// executeTask runs the task and records metrics for it
func (o *Orchestrator) executeTask(ctx context.Context, st tasks.ScheduledTask) error {
	start := time.Now()
	runner := newTaskRunnerImpl(o, st.Task, st.Op)
	err := st.Task.Run(ctx, st, runner)

	if err != nil {
		runner.Logger(ctx).Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		runner.Logger(ctx).Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(st.Task.RepoID(), st.Task.PlanID(), st.Task.Type(), time.Since(start).Seconds(), taskMetricStatus(ctx, err))

	return err
}

// taskMetricStatus classifies a task result for metrics. Cancellations (by the
// user or by shutdown) and attempts that will be retried are not failures.
func taskMetricStatus(ctx context.Context, err error) metric.TaskStatus {
	var retryErr *tasks.TaskRetryError
	switch {
	case err == nil:
		return metric.TaskStatusSuccess
	case errors.Is(err, tasks.TaskCancelledError{}) || ctx.Err() != nil:
		return metric.TaskStatusCancelled
	case errors.As(err, &retryErr):
		return metric.TaskStatusRetrying
	default:
		return metric.TaskStatusFailed
	}
}

// getCancelRequestedStatus returns the terminal status requested by an explicit
// CancelOperation call targeting a running operation, if one was made.
func (o *Orchestrator) getCancelRequestedStatus(opId int64) (v1.OperationStatus, bool) {
	o.taskCancelMu.Lock()
	defer o.taskCancelMu.Unlock()
	status, ok := o.taskCancelStatus[opId]
	return status, ok
}

// updateOperationStatus updates the operation's status based on the task execution result
func (o *Orchestrator) updateOperationStatus(ctx context.Context, op *v1.Operation, err error) {
	if err != nil {
		// Check whether this operation's context was cancelled by an explicit
		// CancelOperation request (e.g. a user hitting cancel in the UI) rather
		// than by instance shutdown.
		cancelStatus, cancelRequested := o.getCancelRequestedStatus(op.Id)
		cancelRequested = cancelRequested && ctx.Err() != nil

		// Handle different error types
		var taskRetryError *tasks.TaskRetryError
		if errors.Is(err, tasks.TaskCancelledError{}) {
			op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
		} else if errors.As(err, &taskRetryError) {
			op.Status = v1.OperationStatus_STATUS_PENDING
		} else if cancelRequested {
			op.Status = cancelStatus
		} else {
			op.Status = v1.OperationStatus_STATUS_ERROR
		}

		// Prepend the error to the display message
		if op.DisplayMessage != "" {
			op.DisplayMessage = err.Error() + "\n\n" + op.DisplayMessage
		} else {
			op.DisplayMessage = err.Error()
		}

		if cancelRequested {
			if cancelStatus == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
				op.DisplayMessage += "\n\nnote: task was cancelled by system"
			} else {
				op.DisplayMessage += "\n\nnote: task was cancelled by user request"
			}
		} else if ctx.Err() != nil {
			op.DisplayMessage += "\n\nnote: task was interrupted by context cancellation or instance shutdown"
		}
	}

	// Set end time and update final status
	op.UnixTimeEndMs = time.Now().UnixMilli()
	if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
		op.Status = v1.OperationStatus_STATUS_SUCCESS
	}

	// Update the operation in the log; ignore ErrNotExist when a task (e.g.
	// forgetSnapshotHelper) intentionally deleted its own operation.
	if updateErr := o.OpLog.Update(op); updateErr != nil && !errors.Is(updateErr, oplog.ErrNotExist) {
		zap.S().Errorf("failed to update operation in oplog: %v", updateErr)
	}
}

// ScheduleTask schedules a task for execution and returns the scheduled operation's ID
// (assigned by OpLog.Add inside CreateUnscheduledTask), or 0 when the task produced no
// operation or was never scheduled.
func (o *Orchestrator) ScheduleTask(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	return o.scheduleTaskLocked(t, priority, false, callbacks...)
}

func (o *Orchestrator) scheduleTaskLocked(t tasks.Task, priority int, isDefault bool, callbacks ...func(error)) (int64, error) {
	o.mu.Lock()
	stopped := o.stopped
	o.mu.Unlock()
	if stopped {
		return 0, fmt.Errorf("schedule task %q: %w", t.Name(), ErrOrchestratorStopped)
	}

	nextRun, err := o.CreateUnscheduledTask(t, priority, o.curTime())
	if err != nil {
		return 0, err
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		for _, cb := range callbacks {
			go cb(nil)
		}
		return 0, nil
	}

	stc := stContainer{
		ScheduledTask: nextRun,
		priority:      priority,
		isDefault:     isDefault,
		callbacks:     callbacks,
		resetGen:      o.queueResetGen,
	}

	o.taskQueue.Enqueue(nextRun.RunAt, priority, stc)
	if isDefault && t.Type() == tasks.TaskTypeBackup {
		o.trackScheduledBackupLocked(nextRun.Op)
	}
	if isPendingInitializeTask(t) {
		o.trackActiveInitLocked(nextRun.Op, t.RepoID())
	}
	zap.L().Info("scheduled task", zap.String("task", t.Name()), zap.String("runAt", nextRun.RunAt.Format(time.RFC3339)))
	return nextRun.Op.GetId(), nil
}

func (o *Orchestrator) CreateUnscheduledTask(t tasks.Task, priority int, curTime time.Time) (tasks.ScheduledTask, error) {
	nextRun, err := t.Next(curTime, newTaskRunnerImpl(o, t, nil))
	if err != nil {
		return tasks.NeverScheduledTask, fmt.Errorf("finding run time for task %q: %w", t.Name(), err)
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		return tasks.NeverScheduledTask, nil
	}
	nextRun.Task = t

	if nextRun.Op != nil {
		cfg, err := o.effectiveConfig()
		if err != nil {
			return tasks.NeverScheduledTask, fmt.Errorf("get config for task %q: %w", t.Name(), err)
		}
		instanceID := cfg.GetInstance()

		nextRun.Op.InstanceId = instanceID
		nextRun.Op.PlanId = t.PlanID()
		nextRun.Op.RepoId = t.Repo().GetId()
		nextRun.Op.RepoGuid = t.Repo().GetGuid()
		nextRun.Op.Status = v1.OperationStatus_STATUS_PENDING
		nextRun.Op.UnixTimeStartMs = nextRun.RunAt.UnixMilli()

		if err := o.OpLog.Add(nextRun.Op); err != nil {
			return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
		}
	}
	return nextRun, nil
}

func (o *Orchestrator) Config() *v1.Config {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.config == nil {
		return nil
	}
	return proto.Clone(o.config).(*v1.Config)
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
	o.scheduleMu.Lock()
	now := o.curTime()

	o.mu.Lock()
	plan := config.FindPlan(o.config, planID)
	if plan == nil {
		o.mu.Unlock()
		o.scheduleMu.Unlock()
		return nil, fmt.Errorf("pause plan %q: %w", planID, ErrPlanNotFound)
	}
	plan = proto.Clone(plan).(*v1.Plan)
	var repoProto *v1.Repo
	if r := config.FindRepo(o.config, plan.Repo); r != nil {
		repoProto = proto.Clone(r).(*v1.Repo)
	}
	instanceID := o.config.GetInstance()
	stopped := o.stopped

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

	var discarded []discardedTask
	var scheduleErr error
	if o.OpLog != nil && repoProto != nil && !stopped {
		o.taskQueue.Filter(func(c *stContainer) bool {
			if c.isDefault && c.Task != nil && c.Task.Type() == tasks.TaskTypeBackup && c.Task.PlanID() == plan.GetId() {
				discarded = append(discarded, discardedTask{
					container: *c,
					err:       fmt.Errorf("%w: plan pause updated", tasks.TaskCancelledError{}),
				})
				return false
			}
			return true
		})
		for _, d := range discarded {
			o.untrackScheduledBackupLocked(d.container.Op)
		}
		o.cleanupDiscardedOps(discarded)

		key := backupKey{instanceID: instanceID, repoGUID: repoProto.GetGuid(), planID: plan.GetId()}
		running := false
		for _, activeKey := range o.scheduledBackupOps {
			if activeKey == key {
				running = true
				break
			}
		}
		if !running {
			_, scheduleErr = o.scheduleTaskLocked(tasks.NewScheduledBackupTask(repoProto, plan), tasks.TaskPriorityDefault, true)
		}
	}
	o.scheduleMu.Unlock()

	o.notifyDiscardedTasks(discarded)
	o.OnRuntimeStateChange.Emit(struct{}{})
	return BuildRuntimeState(now, states), scheduleErr
}
