package tasks

import (
	"context"
	"io"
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
	TaskPriorityInteractive    = 1 << 6 // highest priority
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
)

// ScheduleContext provides read-only state needed to compute when a recurring task should next run.
type ScheduleContext interface {
	// InstanceID returns the instance ID executing this task.
	InstanceID() string
	// GetOperation returns the operation with the given ID.
	GetOperation(id int64) (*v1.Operation, error)
	// QueryOperations queries the operation log.
	QueryOperations(oplog.Query, func(*v1.Operation) error) error
	// GetRepo returns the repo with the given ID.
	GetRepo(repoID string) (*v1.Repo, error)
	// GetPlan returns the plan with the given ID.
	GetPlan(planID string) (*v1.Plan, error)
	// Config returns the current config.
	Config() *v1.Config
	// PlanPausedUntil returns the time until which planID is paused in memory, or zero time if not paused.
	PlanPausedUntil(planID string) time.Time
}

// TaskRunner is an interface for running tasks. It is used by tasks to create operations and write logs.
type TaskRunner interface {
	ScheduleContext
	// CreateOperation creates the operation in storage and sets the operation ID in the task.
	CreateOperation(...*v1.Operation) error
	// UpdateOperation updates the operation in storage. It must be called after CreateOperation.
	UpdateOperation(...*v1.Operation) error
	// DeleteOperation deletes the operation from storage.
	DeleteOperation(...int64) error
	// ExecuteHooks executes hooks for the given events.
	ExecuteHooks(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error
	// ResolveBackupPaths resolves the complete effective backup path list (defaulting to plan.GetPaths())
	// and non-fatal warnings to pass to RepoOrchestrator.Backup.
	ResolveBackupPaths(ctx context.Context, plan *v1.Plan) (paths []string, warnings []string, err error)
	// GetRepoOrchestrator returns the orchestrator for the repo with the given ID.
	GetRepoOrchestrator(repoID string) (RepoOrchestrator, error)
	// ScheduleTask schedules a task to run at a specific time.
	ScheduleTask(task Task, priority int) error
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

// IsZero reports whether s represents an unscheduled zero value.
func (s ScheduledTask) IsZero() bool {
	return s.Task == nil && s.RunAt.IsZero() && s.Op == nil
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

// Task is a unit of executable work managed by the orchestrator.
// One-off tasks implement only Task; repeating tasks also implement RecurringTask.
type Task interface {
	Name() string                                                      // human readable name for this task.
	Type() string                                                      // simple string 'type' for this task.
	PlanID() string                                                    // the ID of the plan this task is associated with.
	RepoID() string                                                    // the ID of the repo this task is associated with.
	Repo() *v1.Repo                                                    // the repo this task is associated with.
	NewOperation() *v1.Operation                                       // returns the operation prototype for an execution, or nil if unlogged.
	Run(ctx context.Context, op *v1.Operation, runner TaskRunner) error // executes the task.
}

// RecurringTask is implemented by tasks that compute their own next run time.
type RecurringTask interface {
	Task
	NextRun(now time.Time, sc ScheduleContext) (time.Time, error)
}

type BaseTask struct {
	TaskType     string
	TaskName     string
	TaskPlanID   string
	TaskRepo     *v1.Repo
	PlanOptional bool // if true, the task only operates on Repo and does not require TaskPlanID to remain in config.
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

type GenericOneoffTask struct {
	BaseTask
	RunAt   time.Time
	FlowID  int64         // the ID of the flow this task is associated with.
	ProtoOp *v1.Operation // the prototype operation for this class of task.
	Do      func(ctx context.Context, op *v1.Operation, runner TaskRunner) error
}

// ScheduledAt returns the requested run time for the one-off task, or zero for immediate execution.
func (o *GenericOneoffTask) ScheduledAt() time.Time {
	return o.RunAt
}

func (o *GenericOneoffTask) NewOperation() *v1.Operation {
	if o.ProtoOp == nil {
		return nil
	}
	op := proto.Clone(o.ProtoOp).(*v1.Operation)
	op.FlowId = o.FlowID
	return op
}

func (g *GenericOneoffTask) Run(ctx context.Context, op *v1.Operation, runner TaskRunner) error {
	return g.Do(ctx, op, runner)
}
