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
	_ tasks.TaskRunner        = &taskRunnerImpl{}
	_ tasks.PlanPauseProvider = &taskRunnerImpl{}
	_ tasks.TaskRunner        = lockedTaskRunner{}
	_ tasks.PlanPauseProvider = lockedTaskRunner{}
)

// lockedTaskRunner is used exclusively during Task.Next while o.mu is already
// held. It reads o.config and o.pausedPlans directly without cloning o.config
// or re-acquiring o.mu.
type lockedTaskRunner struct {
	*taskRunnerImpl
}

func (r lockedTaskRunner) InstanceID() string {
	if cfg, err := r.orchestrator.effectiveConfigLocked(); err == nil {
		return cfg.GetInstance()
	}
	return ""
}

func (r lockedTaskRunner) GetRepo(repoID string) (*v1.Repo, error) {
	if repo, err := r.orchestrator.getRepoLocked(repoID); err == nil {
		return repo, nil
	}
	if repoID == r.t.RepoID() && r.t.Repo() != nil {
		return r.t.Repo(), nil
	}
	return nil, fmt.Errorf("get repo %q: %w", repoID, ErrRepoNotFound)
}

func (r lockedTaskRunner) GetPlan(planID string) (*v1.Plan, error) {
	return r.orchestrator.getPlanLocked(planID)
}

func (r lockedTaskRunner) PlanPausedUntil(planID string) time.Time {
	return r.orchestrator.planPausedUntilLocked(planID)
}

func (r lockedTaskRunner) Config() *v1.Config {
	if cfg, err := r.orchestrator.effectiveConfigLocked(); err == nil {
		return cfg
	}
	return nil
}

func newTaskRunnerImpl(orchestrator *Orchestrator, task tasks.Task, op *v1.Operation) *taskRunnerImpl {
	return &taskRunnerImpl{
		orchestrator: orchestrator,
		t:            task,
		op:           op,
	}
}

func (t *taskRunnerImpl) InstanceID() string {
	if id := t.orchestrator.InstanceID(); id != "" {
		return id
	}
	if cfg, err := t.orchestrator.effectiveConfig(); err == nil {
		return cfg.GetInstance()
	}
	return ""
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

func (t *taskRunnerImpl) ExecuteHooks(ctx context.Context, events []v1.Hook_Condition, vars tasks.HookVars) error {
	vars.Task = t.t.Name()
	if t.op != nil {
		vars.Duration = time.Since(time.UnixMilli(t.op.UnixTimeStartMs))
	}

	vars.CurTime = time.Now()

	cfg := t.orchestrator.Config()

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

func (t *taskRunnerImpl) PlanPausedUntil(planID string) time.Time {
	return t.orchestrator.PlanPausedUntil(planID)
}

func (t *taskRunnerImpl) ScheduleTask(task tasks.Task, priority int) error {
	_, err := t.orchestrator.ScheduleTask(task, priority)
	return err
}

func (t *taskRunnerImpl) Config() *v1.Config {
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
