package tasks

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// RepoOrchestrator is the interface for repo operations that tasks depend on.
// The concrete implementation is in the repo package.
type RepoOrchestrator interface {
	UnlockIfAutoEnabled(ctx context.Context) error
	Unlock(ctx context.Context, output io.Writer) error
	Exists(ctx context.Context) error
	Init(ctx context.Context, output io.Writer) error
	RepoGUID() (string, error)
	Backup(ctx context.Context, plan *v1.Plan, paths []string, dryRun bool, progressCallback func(event *restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error)
	Forget(ctx context.Context, policy *v1.RetentionPolicy, opts ...repo.Option) ([]*v1.ResticSnapshot, error)
	ForgetSnapshot(ctx context.Context, snapshotId string) error
	Prune(ctx context.Context, output io.Writer) error
	Check(ctx context.Context, output io.Writer) error
	Stats(ctx context.Context) (*v1.RepoStats, error)
	Restore(ctx context.Context, snapshotId string, snapshotPath string, target string, progressCallback func(event *v1.RestoreProgressEntry)) (*v1.RestoreProgressEntry, error)
	Snapshots(ctx context.Context) ([]*restic.Snapshot, error)
	AddTags(ctx context.Context, snapshotIDs []string, tags []string) error
	RunCommand(ctx context.Context, command string, writer io.Writer) error
}

// BackupPathResolver resolves the complete effective backup path list and any non-fatal warnings
// (which mark the backup operation STATUS_WARNING) for a plan before restic runs.
// When no special path resolution applies, implementations return plan.GetPaths().
type BackupPathResolver interface {
	ResolveBackupPaths(ctx context.Context, plan *v1.Plan) (paths []string, warnings []string, err error)
}

// ScheduleContext is the read-only context passed to Task.Next when computing a
// task's next run time. Keeping it narrow ensures Next cannot mutate
// orchestrator state or re-enter locks held by the scheduler.
type ScheduleContext interface {
	InstanceID() string
	GetRepo(repoID string) (*v1.Repo, error)
	GetPlan(planID string) (*v1.Plan, error)
	PlanPausedUntil(planID string) time.Time
	// RescheduleAfter returns a non-zero lower bound for lastRan when rescheduling
	// after a cancelled run; otherwise it returns the zero time.
	RescheduleAfter() time.Time
	QueryOperations(oplog.Query, func(*v1.Operation) error) error
}

var NeverScheduledTask = ScheduledTask{}

const (
	PlanForUnassociatedOperations       = "_unassociated_"
	InstanceIDForUnassociatedOperations = "_unassociated_"
	PlanForSystemTasks                  = "_system_" // plan for system tasks e.g. garbage collection, prune, stats, etc.

	TaskPriorityStats          = 0
	TaskPriorityDefault        = 1 << 1 // default priority
	TaskPriorityForget         = 1 << 2
	TaskPriorityIndexSnapshots = 1 << 3
	TaskPriorityCheck          = 1 << 4 // check should always run after prune.
	TaskPriorityPrune          = 1 << 5
	TaskPriorityInteractive    = 1 << 6 // highest priority for tasks a user can request
	TaskPriorityUnlock         = 1 << 7 // stale locks are removed before any other task runs.
)

// IsSyntheticPlanID reports whether planID is empty or one of Backrest's
// built-in non-user plan sentinels (_system_, _unassociated_).
func IsSyntheticPlanID(planID string) bool {
	return planID == "" || planID == PlanForSystemTasks || planID == PlanForUnassociatedOperations
}

// Task type identifiers returned by Task.Type(). These are also used as the
// task_type label on exported Prometheus metrics, so changing a value is a
// breaking change for users' dashboards and alerts.
const (
	TaskTypeBackup          = "backup"
	TaskTypeForget          = "forget"
	TaskTypeScheduledForget = "scheduled_forget"
	TaskTypePrune           = "prune"
	TaskTypeCheck           = "check"
	TaskTypeStats           = "stats"
	TaskTypeRestore         = "restore"
	TaskTypeRunCommand      = "run_command"
	TaskTypeForgetSnapshot  = "forget_snapshot"
	TaskTypeIndexSnapshots  = "index_snapshots"
	TaskTypeCollectGarbage  = "collect_garbage"
	TaskTypeHook            = "hook"
	TaskTypeUnlock          = "unlock"
	TaskTypeInitialize      = "initialize"
)

// TaskRunner is an interface for running tasks. It is used by tasks to create operations and write logs.
type TaskRunner interface {
	// InstanceID returns the instance ID executing this task.
	InstanceID() string
	// GetOperation returns the operation with the given ID.
	GetOperation(id int64) (*v1.Operation, error)
	// CreateOperation creates the operation in storage and sets the operation ID in the task.
	CreateOperation(...*v1.Operation) error
	// UpdateOperation updates the operation in storage. It must be called after CreateOperation.
	UpdateOperation(...*v1.Operation) error
	// DeleteOperation deletes the operation from storage.
	DeleteOperation(...int64) error
	// QueryOperations queries the operation log.
	QueryOperations(oplog.Query, func(*v1.Operation) error) error
	// AddFlowStep appends a follow-up task to execute sequentially within the active flow.
	AddFlowStep(task Task) error
	// ReportOutcome records task-level status, warnings, and scope-local hook variables.
	ReportOutcome(result ScopeResult)
	// GetRepo returns the repo with the given ID.
	GetRepo(repoID string) (*v1.Repo, error)
	// GetPlan returns the plan with the given ID.
	GetPlan(planID string) (*v1.Plan, error)
	// ResolveBackupPaths resolves the complete effective backup path list (defaulting to plan.GetPaths())
	// and non-fatal warnings to pass to RepoOrchestrator.Backup.
	ResolveBackupPaths(ctx context.Context, plan *v1.Plan) (paths []string, warnings []string, err error)
	// GetRepoOrchestrator returns the orchestrator for the repo with the given ID.
	GetRepoOrchestrator(repoID string) (RepoOrchestrator, error)
	// RepoOrchestratorFor constructs an orchestrator for the given repo proto
	// directly (used by initialization tasks before the repo is active in config).
	RepoOrchestratorFor(repo *v1.Repo) (RepoOrchestrator, error)
	// CommitRepoGUID persists a discovered or newly initialized repository GUID
	// into configuration if the repo still matches uri and has an empty or legacy
	// placeholder GUID, refreshing the orchestrator config on update.
	// Returns the committed repo snapshot (or nil if already matched) and
	// newlyInitialized=true when the repo transitioned from an empty pending GUID.
	CommitRepoGUID(repoID, uri, guid string) (committed *v1.Repo, newlyInitialized bool, err error)
	// ScheduleTask schedules a task to run at a specific time.
	ScheduleTask(task Task, priority int) error
	// Config returns the current config.
	Config() *v1.Config
	// Logger returns the logger.
	Logger(ctx context.Context) *zap.Logger
	// LogrefWriter returns a writer that can be used to track streaming operation output.
	LogrefWriter() (id string, w io.WriteCloser, err error)
}

// ScheduledTask is a task that is scheduled to run at a specific time.
type ScheduledTask struct {
	Task  Task          // the task to run
	RunAt time.Time     // the time at which the task should be run.
	Op    *v1.Operation // operation associated with this execution of the task.
}

func (s ScheduledTask) Eq(other ScheduledTask) bool {
	return s.Task == other.Task && s.RunAt.Equal(other.RunAt)
}

func (s ScheduledTask) Less(other ScheduledTask) bool {
	if s.RunAt.Equal(other.RunAt) {
		return s.Task.Name() < other.Task.Name()
	}
	return s.RunAt.Before(other.RunAt)
}

// Task is a task that can be scheduled to run at a specific time.
type Task interface {
	Name() string                                                        // human readable name for this task.
	Type() string                                                        // simple string 'type' for this task.
	Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error)     // returns the next scheduled task.
	Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error  // run the task.
	PlanID() string                                                      // the ID of the plan this task is associated with.
	RepoID() string                                                      // the ID of the repo this task is associated with.
	Repo() *v1.Repo                                                      // the repo this task is associated with.
	RequiresPlanInConfig() bool                                          // whether the task requires its PlanID to remain configured.
	Scope() v1.Hook_Scope                                                // hook scope for this task; SCOPE_UNSPECIFIED omits hook and flow framing.
}

type BaseTask struct {
	TaskType     string
	TaskName     string
	TaskPlanID   string
	TaskRepo     *v1.Repo
	PlanOptional bool          // if true, the task only operates on Repo and does not require TaskPlanID to remain in config.
	TaskScope    v1.Hook_Scope // hook scope for this task; zero value (SCOPE_UNSPECIFIED) omits hook and flow framing.
}

func (b BaseTask) Type() string {
	return b.TaskType
}

func (b BaseTask) Name() string {
	return b.TaskName
}

func (b BaseTask) PlanID() string {
	return b.TaskPlanID
}

func (b BaseTask) RepoID() string {
	if b.TaskRepo == nil {
		return ""
	}
	return b.TaskRepo.Id
}

func (b BaseTask) Repo() *v1.Repo {
	return b.TaskRepo
}

// RequiresPlanInConfig reports whether the task depends on its PlanID
// remaining configured. Tasks with synthetic plan IDs or PlanOptional=true
// return false.
func (b BaseTask) RequiresPlanInConfig() bool {
	return !b.PlanOptional && !IsSyntheticPlanID(b.TaskPlanID)
}

func (b BaseTask) Scope() v1.Hook_Scope {
	return b.TaskScope
}

type GenericOneoffTask struct {
	BaseTask
	RunAt   time.Time
	FlowID  int64         // the ID of the flow this task is associated with.
	ProtoOp *v1.Operation // the prototype operation for this class of task.
	Do      func(ctx context.Context, st ScheduledTask, runner TaskRunner) error
}

func (o *GenericOneoffTask) Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error) {
	var op *v1.Operation
	if o.ProtoOp != nil {
		op = proto.Clone(o.ProtoOp).(*v1.Operation)
		op.FlowId = o.FlowID
	}

	return ScheduledTask{
		RunAt: o.RunAt,
		Op:    op,
	}, nil
}

func (g *GenericOneoffTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	return g.Do(ctx, st, runner)
}

type lazyOutputLogrefWriter struct {
	mu        sync.Mutex
	runner    TaskRunner
	op        *v1.Operation
	setLogref func(string)
	writer    io.WriteCloser
}

func (l *lazyOutputLogrefWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.writer == nil {
		liveID, w, err := l.runner.LogrefWriter()
		if err != nil {
			return 0, fmt.Errorf("create logref writer: %w", err)
		}
		l.writer = w
		if liveID != "" {
			l.setLogref(liveID)
			if err := l.runner.UpdateOperation(l.op); err != nil {
				return 0, fmt.Errorf("update operation: %w", err)
			}
		}
	}
	return l.writer.Write(p)
}

func (l *lazyOutputLogrefWriter) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.writer == nil {
		return nil
	}
	w := l.writer
	l.writer = nil
	return w.Close()
}

func runWithOutputLogref(runner TaskRunner, op *v1.Operation, setLogref func(string), fn func(io.Writer) error) error {
	lw := &lazyOutputLogrefWriter{
		runner:    runner,
		op:        op,
		setLogref: setLogref,
	}
	defer lw.Close()
	if err := fn(lw); err != nil {
		return err
	}
	if err := lw.Close(); err != nil {
		return fmt.Errorf("close logref writer: %w", err)
	}
	return nil
}
