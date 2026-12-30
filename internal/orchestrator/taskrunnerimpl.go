package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/hook"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// taskRunnerImpl is an implementation of TaskRunner for the default orchestrator.
type taskRunnerImpl struct {
	orchestrator *Orchestrator
	t            tasks.Task
	op           *v1.Operation
}

var (
	_ tasks.TaskRunner      = &taskRunnerImpl{}
	_ tasks.ScheduleContext = lockedScheduleContext{}
)

// lockedScheduleContext is the narrow read-only ScheduleContext passed to
// Task.Next while o.mu is already held. It reads o.config and o.pausedPlans
// directly without cloning o.config or re-acquiring o.mu.
type lockedScheduleContext struct {
	o               *Orchestrator
	t               tasks.Task
	rescheduleAfter time.Time
}

func (s lockedScheduleContext) InstanceID() string {
	if cfg, err := s.o.effectiveConfigLocked(); err == nil {
		return cfg.GetInstance()
	}
	return ""
}

func (s lockedScheduleContext) GetRepo(repoID string) (*v1.Repo, error) {
	if repo, err := s.o.getRepoLocked(repoID); err == nil {
		return repo, nil
	}
	if repoID == s.t.RepoID() && s.t.Repo() != nil {
		return s.t.Repo(), nil
	}
	return nil, fmt.Errorf("get repo %q: %w", repoID, ErrRepoNotFound)
}

func (s lockedScheduleContext) GetPlan(planID string) (*v1.Plan, error) {
	return s.o.getPlanLocked(planID)
}

func (s lockedScheduleContext) PlanPausedUntil(planID string) time.Time {
	return s.o.planPausedUntilLocked(planID)
}

func (s lockedScheduleContext) RescheduleAfter() time.Time {
	return s.rescheduleAfter
}

func (s lockedScheduleContext) QueryOperations(q oplog.Query, fn func(*v1.Operation) error) error {
	if s.o.OpLog == nil {
		return nil
	}
	return s.o.OpLog.Query(q, fn)
}

func newTaskRunnerImpl(orchestrator *Orchestrator, task tasks.Task, op *v1.Operation) *taskRunnerImpl {
	return &taskRunnerImpl{
		orchestrator: orchestrator,
		t:            task,
		op:           op,
	}
}

func (t *taskRunnerImpl) InstanceID() string {
	return t.Config().GetInstance()
}

func (t *taskRunnerImpl) GetOperation(id int64) (*v1.Operation, error) {
	return t.orchestrator.OpLog.Get(id)
}

func (t *taskRunnerImpl) CreateOperation(op ...*v1.Operation) error {
	instanceID := t.InstanceID()
	for _, o := range op {
		if o.InstanceId != "" {
			continue
		}
		o.InstanceId = instanceID
	}
	return t.orchestrator.OpLog.Add(op...)
}

func (t *taskRunnerImpl) UpdateOperation(op ...*v1.Operation) error {
	instanceID := t.InstanceID()
	for _, o := range op {
		if o.InstanceId != "" {
			continue
		}
		o.InstanceId = instanceID
	}
	return t.orchestrator.OpLog.Update(op...)
}

func (t *taskRunnerImpl) DeleteOperation(id ...int64) error {
	return t.orchestrator.OpLog.Delete(id...)
}

func (t *taskRunnerImpl) QueryOperations(q oplog.Query, fn func(*v1.Operation) error) error {
	return t.orchestrator.OpLog.Query(q, fn)
}

func (t *taskRunnerImpl) ExecuteHooks(ctx context.Context, events []v1.Hook_Condition, vars tasks.HookVars) (retErr error) {
	vars.Task = t.t.Name()
	vars.CurTime = t.orchestrator.curTime()
	if t.op != nil {
		vars.Duration = vars.CurTime.Sub(time.UnixMilli(t.op.UnixTimeStartMs))
	}

	cfg, err := t.orchestrator.effectiveConfig()
	if err != nil {
		return fmt.Errorf("get config for hooks: %w", err)
	}
	vars.Instance = tasks.InstanceVars{Id: cfg.GetInstance()}

	repoID := t.t.RepoID()
	planID := t.t.PlanID()
	if repo := config.FindRepo(cfg, repoID); repo != nil {
		vars.Repo = repo
	} else if t.t.Repo() != nil {
		vars.Repo = t.t.Repo()
	}
	if planID != "" {
		vars.Plan = config.FindPlan(cfg, planID)
	}
	if vars.Plan == nil {
		vars.Plan = &v1.Plan{
			Id: planID, // make a fake plan that conveys only the ID, e.g. for unassociated operations OR system plan.
		}
	}

	hookTasks, err := hook.TasksTriggeredByEventWithRegistry(t.orchestrator.hookRegistry, cfg, repoID, planID, t.op, events, vars)
	if err != nil {
		return err
	}

	if t.op != nil && slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_START) {
		defer func() {
			if retErr != nil {
				if rbErr := hook.RollbackFlow(ctx, t.orchestrator.hookRegistry, planID, t.op.GetFlowId()); rbErr != nil {
					t.Logger(ctx).Sugar().Errorf("failed to roll back hook flow state: %v", rbErr)
				}
			}
		}()
	}

	for _, task := range hookTasks {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := t.orchestrator.createScheduledTask(task, t.orchestrator.curTime())
		if err != nil {
			return fmt.Errorf("creating task for hook: %w", err)
		}
		err = t.orchestrator.RunTask(ctx, st)
		if err != nil && ctx.Err() != nil {
			return fmt.Errorf("%v: %w", task.Name(), err)
		}
		if hook.IsHaltingError(err) {
			var cancelErr *hook.HookErrorRequestCancel
			var retryErr *hook.HookErrorRetry
			if errors.As(err, &cancelErr) {
				return fmt.Errorf("%v: %w: %w", task.Name(), tasks.TaskCancelledError{}, cancelErr.Err)
			} else if errors.As(err, &retryErr) {
				return fmt.Errorf("%v: %w", task.Name(), &tasks.TaskRetryError{
					Err:     retryErr.Err,
					Backoff: retryErr.Backoff,
				})
			}
			return fmt.Errorf("%v: %w", task.Name(), err)
		}
	}
	return nil
}

func (t *taskRunnerImpl) GetRepo(repoID string) (*v1.Repo, error) {
	r, err := t.orchestrator.GetRepo(repoID)
	if err == nil {
		return r, nil
	}
	if repoID == t.t.RepoID() && t.t.Repo() != nil {
		return t.t.Repo(), nil
	}
	return nil, err
}

func (t *taskRunnerImpl) GetPlan(planID string) (*v1.Plan, error) {
	return t.orchestrator.GetPlan(planID)
}

func (t *taskRunnerImpl) GetRepoOrchestrator(repoID string) (tasks.RepoOrchestrator, error) {
	if t.t.Type() == tasks.TaskTypeInitialize && repoID == t.t.RepoID() && t.t.Repo() != nil {
		cfg, err := t.orchestrator.effectiveConfig()
		if err != nil {
			return nil, fmt.Errorf("get config for repo %q: %w", repoID, err)
		}
		return t.orchestrator.NewRepoOrchestrator(cfg, t.t.Repo())
	}
	return t.orchestrator.GetRepoOrchestrator(repoID)
}

func (t *taskRunnerImpl) ResolveBackupPaths(ctx context.Context, plan *v1.Plan) ([]string, []string, error) {
	resolver := t.orchestrator.backupPathResolver
	if resolver == nil {
		return plan.GetPaths(), nil, nil
	}
	return resolver.ResolveBackupPaths(ctx, plan)
}

func (t *taskRunnerImpl) ScheduleTask(task tasks.Task, priority int) error {
	_, err := t.orchestrator.ScheduleTask(task, priority)
	return err
}

func (t *taskRunnerImpl) Config() *v1.Config {
	if t.orchestrator == nil {
		return nil
	}
	if cfg, err := t.orchestrator.effectiveConfig(); err == nil {
		return cfg
	}
	return nil
}

func (t *taskRunnerImpl) Logger(ctx context.Context) *zap.Logger {
	return logging.Logger(ctx, "[tasklog] ").Named(t.t.Name())
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }

func (t *taskRunnerImpl) LogrefWriter() (string, io.WriteCloser, error) {
	if t.orchestrator.logStore == nil {
		return "", nopWriteCloser{Writer: io.Discard}, nil
	}
	logID := "c-" + uuid.New().String()
	writer, err := t.orchestrator.logStore.Create(logID, t.op.GetId(), time.Duration(0))
	return logID, writer, err
}

// readOnlyTaskRunner wraps a TaskRunner and blocks methods that mutate state.
type readOnlyTaskRunner struct {
	tasks.TaskRunner
}

var _ tasks.TaskRunner = &readOnlyTaskRunner{}

func (r *readOnlyTaskRunner) CreateOperation(op ...*v1.Operation) error { return nil }

func (r *readOnlyTaskRunner) UpdateOperation(op ...*v1.Operation) error { return nil }

func (r *readOnlyTaskRunner) DeleteOperation(id ...int64) error { return nil }

func (r *readOnlyTaskRunner) ExecuteHooks(ctx context.Context, events []v1.Hook_Condition, vars tasks.HookVars) error {
	return nil
}

func (r *readOnlyTaskRunner) GetRepoOrchestrator(repoID string) (tasks.RepoOrchestrator, error) {
	return nil, errors.New("repo orchestrator is not available in read-only task runner")
}

func (r *readOnlyTaskRunner) ScheduleTask(task tasks.Task, priority int) error { return nil }

func (r *readOnlyTaskRunner) LogrefWriter() (string, io.WriteCloser, error) {
	return "", &nopWriteCloser{io.Discard}, nil
}

// NewReadOnlyTaskRunner returns a TaskRunner that behaves like a real task
// runner for hook execution but does not modify state (e.g. oplog, schedule,
// log storage). It's intended for testing hooks without side effects.
func NewReadOnlyTaskRunner(o *Orchestrator, t tasks.Task) tasks.TaskRunner {
	return &readOnlyTaskRunner{newTaskRunnerImpl(o, t, nil)}
}
