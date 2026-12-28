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
}

var (
	_ tasks.ScheduleContext = &taskRunnerImpl{}
	_ tasks.TaskRunner      = &taskRunnerImpl{}
)

func newTaskRunnerImpl(orchestrator *Orchestrator, task tasks.Task, op *v1.Operation) *taskRunnerImpl {
	return &taskRunnerImpl{
		orchestrator: orchestrator,
		t:            task,
		op:           op,
	}
}

func (t *taskRunnerImpl) InstanceID() string {
	return t.orchestrator.Config().GetInstance()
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

	repoID := t.t.RepoID()
	planID := t.t.PlanID()
	var plan *v1.Plan
	if repo, err := t.GetRepo(repoID); err == nil && repo != nil {
		vars.Repo = repo
	} else if repo := config.FindRepo(cfg, repoID); repo != nil {
		vars.Repo = repo
	}
	if planID != "" {
		plan, _ = t.GetPlan(planID)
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
	return t.orchestrator.GetPlan(planID)
}

func (t *taskRunnerImpl) GetRepoOrchestrator(repoID string) (tasks.RepoOrchestrator, error) {
	return t.orchestrator.GetRepoOrchestrator(repoID)
}

func (t *taskRunnerImpl) ResolveBackupPaths(ctx context.Context, plan *v1.Plan) ([]string, []string, error) {
	var (
		paths    []string
		warnings []string
		err      error
	)
	resolver := t.orchestrator.backupPathResolver
	if resolver == nil {
		paths = plan.GetPaths()
	} else {
		paths, warnings, err = resolver.ResolveBackupPaths(ctx, plan)
		if err != nil {
			return nil, nil, err
		}
	}
	if t.orchestrator.securityPolicy != nil {
		for _, p := range paths {
			if cerr := t.orchestrator.securityPolicy.CheckBackupPath(p); cerr != nil {
				return nil, nil, cerr
			}
		}
	}
	return paths, warnings, nil
}

func (t *taskRunnerImpl) PlanPausedUntil(planID string) time.Time {
	return t.orchestrator.PlanPausedUntil(planID)
}

func (t *taskRunnerImpl) ScheduleTask(task tasks.Task, priority int) error {
	_, err := t.orchestrator.ScheduleTask(task, priority)
	return err
}

func (t *taskRunnerImpl) Config() *v1.Config {
	return t.orchestrator.Config()
}

func (t *taskRunnerImpl) Logger(ctx context.Context) *zap.Logger {
	return logging.Logger(ctx, "[tasklog] ").Named(t.t.Name())
}

func (t *taskRunnerImpl) LogrefWriter() (string, io.WriteCloser, error) {
	logID := "c-" + uuid.New().String()
	writer, err := t.orchestrator.logStore.Create(logID, t.op.GetId(), time.Duration(0))
	return logID, writer, err
}
