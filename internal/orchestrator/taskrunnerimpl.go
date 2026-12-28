package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	plan         *v1.Plan   // cache, populated on first call to Plan()
	config       *v1.Config // cache, populated on first call to Config()
}

var _ tasks.TaskRunner = &taskRunnerImpl{}

func newTaskRunnerImpl(orchestrator *Orchestrator, task tasks.Task, op *v1.Operation) *taskRunnerImpl {
	return &taskRunnerImpl{
		config:       orchestrator.Config(),
		orchestrator: orchestrator,
		t:            task,
		op:           op,
	}
}

func (t *taskRunnerImpl) findPlan() (*v1.Plan, error) {
	if t.plan != nil {
		return t.plan, nil
	}
	var err error
	t.plan, err = t.orchestrator.GetPlan(t.t.PlanID())
	return t.plan, err
}

func (t *taskRunnerImpl) InstanceID() string {
	return t.Config().GetInstance()
}

func (t *taskRunnerImpl) GetOperation(id int64) (*v1.Operation, error) {
	return t.orchestrator.OpLog.Get(id)
}

func (t *taskRunnerImpl) CreateOperation(op ...*v1.Operation) error {
	for _, o := range op {
		if o.InstanceId != "" {
			continue
		}
		o.InstanceId = t.InstanceID()
	}
	return t.orchestrator.OpLog.Add(op...)
}

func (t *taskRunnerImpl) UpdateOperation(op ...*v1.Operation) error {
	for _, o := range op {
		if o.InstanceId != "" {
			continue
		}
		o.InstanceId = t.InstanceID()
	}
	return t.orchestrator.OpLog.Update(op...)
}

func (t *taskRunnerImpl) DeleteOperation(id ...int64) error {
	return t.orchestrator.OpLog.Delete(id...)
}

func (t *taskRunnerImpl) QueryOperations(q oplog.Query, fn func(*v1.Operation) error) error {
	return t.orchestrator.OpLog.Query(q, fn)
}

func (t *taskRunnerImpl) ExecuteHooks(ctx context.Context, events []v1.Hook_Condition, vars tasks.HookVars) error {
	vars.Task = t.t.Name()
	if t.op != nil {
		vars.Duration = time.Since(time.UnixMilli(t.op.UnixTimeStartMs))
	}

	vars.CurTime = time.Now()

	cfg := t.orchestrator.Config()
	if cfg == nil {
		cfg = t.Config()
	}

	repoID := t.t.RepoID()
	planID := t.t.PlanID()
	var plan *v1.Plan
	if repo, err := t.GetRepo(repoID); err == nil && repo != nil {
		vars.Repo = repo
	} else if repo := config.FindRepo(cfg, repoID); repo != nil {
		vars.Repo = repo
	}
	if planID != "" {
		plan, _ = t.findPlan()
		vars.Plan = plan
	}
	if vars.Plan == nil {
		vars.Plan = &v1.Plan{
			Id: t.t.PlanID(), // make a fake plan that conveys only the ID, e.g. for unassociated operations OR system plan.
		}
	}

	hookTasks, err := hook.TasksTriggeredByEventWithRegistry(t.orchestrator.hookRegistry, cfg, repoID, planID, t.op, events, vars)
	if err != nil {
		return err
	}

	for _, task := range hookTasks {
		st, err := t.orchestrator.CreateUnscheduledTask(task, tasks.TaskPriorityDefault, time.Now())
		if err != nil {
			return fmt.Errorf("creating task for hook: %w", err)
		}
		if err := t.orchestrator.RunTask(ctx, st); hook.IsHaltingError(err) {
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
	if planID == t.t.PlanID() {
		return t.findPlan() // optimization for the common case of the current plan
	}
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

func (t *taskRunnerImpl) PlanPausedUntil(planID string) time.Time {
	return t.orchestrator.PlanPausedUntil(planID)
}

func (t *taskRunnerImpl) ScheduleTask(task tasks.Task, priority int) error {
	_, err := t.orchestrator.ScheduleTask(task, priority)
	return err
}

func (t *taskRunnerImpl) Config() *v1.Config {
	if t.config != nil || t.orchestrator == nil {
		return t.config
	}
	if cfg, err := t.orchestrator.effectiveConfig(); err == nil {
		t.config = cfg
	}
	return t.config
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
