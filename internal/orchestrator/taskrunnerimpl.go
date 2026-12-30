package orchestrator

import (
	"context"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// taskRunnerImpl is an implementation of TaskRunner for the default orchestrator.
type taskRunnerImpl struct {
	orchestrator  *Orchestrator
	t             tasks.Task
	op            *v1.Operation
	stack         *ScopeStack
	addFlowStep   func(tasks.Task) error
	reportOutcome func(tasks.ScopeResult)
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

func (t *taskRunnerImpl) AssertInScope(scope v1.Hook_Scope) error {
	if t.stack == nil {
		return fmt.Errorf("scope %v is not active (no scope stack)", scope)
	}
	return t.stack.AssertInScope(scope)
}

func (t *taskRunnerImpl) AddFlowStep(task tasks.Task) error {
	if t.addFlowStep == nil {
		return t.ScheduleTask(task, tasks.TaskPriorityDefault)
	}
	return t.addFlowStep(task)
}

func (t *taskRunnerImpl) ReportOutcome(result tasks.ScopeResult) {
	if t.reportOutcome != nil {
		t.reportOutcome(result)
	}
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
	if cfg, err := t.orchestrator.effectiveConfig(); err == nil {
		return cfg
	}
	return nil
}

func (t *taskRunnerImpl) Logger(ctx context.Context) *zap.Logger {
	if l := logging.LoggerFromContext(ctx); l != nil {
		return l
	}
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
