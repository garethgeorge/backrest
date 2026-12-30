package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

func shouldSkipTaskScope(o *Orchestrator, t tasks.Task) bool {
	pol, ok := t.(tasks.TaskScopePolicy)
	if !ok {
		return false
	}
	cfg, err := o.effectiveConfig()
	if err != nil {
		return false
	}
	return pol.ShouldSkipTaskScope(cfg)
}

func (o *Orchestrator) runTaskWithScopeOnly(parentCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation, scope v1.Hook_Scope) error {
	stack := newScopeStack(o, parentCtx)
	return o.runSingleOpWithScope(parentCtx, st, retryCount, originalOp, stack, scope, 0, 0, nil)
}

func (o *Orchestrator) runFlow(parentCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation, rootScope v1.Hook_Scope) error {
	zap.L().Info("running flow", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	flowCtx, flowCancel := context.WithCancel(parentCtx)
	defer flowCancel()

	rootOp, logWriter, registeredOpID, earlyCancelled, earlyErr := o.beginOpExecution(flowCtx, flowCancel, st, retryCount, originalOp)
	if earlyCancelled {
		return earlyErr
	}
	rootClosed := false
	defer func() {
		if !rootClosed {
			o.finishOpRegistration(registeredOpID, logWriter)
		}
	}()

	closeRootLogAndRegistration := func() {
		if !rootClosed {
			rootClosed = true
			o.finishOpRegistration(registeredOpID, logWriter)
		}
	}

	rootOpID := rootOp.GetId()
	flowID := rootOp.GetFlowId()
	step0Ctx := contextWithOpLogWriter(flowCtx, logWriter)

	if shouldSkipTaskScope(o, st.Task) {
		err := o.execTaskUnscoped(step0Ctx, st, rootOp, nil)
		if rootOp != nil {
			o.finalizeOp(step0Ctx, rootOp, err, o.getCancelStatus(registeredOpID))
		}
		closeRootLogAndRegistration()
		return err
	}

	stack := newScopeStack(o, parentCtx)
	flowFrame, err := stack.Push(flowCtx, scopeSpec{
		Scope:        v1.Hook_SCOPE_FLOW,
		TaskName:     st.Task.Name(),
		RepoID:       st.Task.RepoID(),
		FallbackRepo: st.Task.Repo(),
		PlanID:       st.Task.PlanID(),
		FlowID:       flowID,
		ParentOpID:   rootOpID,
		StartedAt:    o.curTime(),
	})
	if err != nil {
		cancelStatus := o.getCancelStatus(registeredOpID)
		err = o.suppressRetryOnCancel(flowCtx, err, cancelStatus)
		if rootOp != nil {
			o.finalizeOp(flowCtx, rootOp, err, cancelStatus)
		}
		closeRootLogAndRegistration()
		return err
	}
	defer func() {
		_ = flowFrame.Pop(flowCtx, tasks.ScopeResult{})
	}()

	var followups []tasks.Task
	addFlowStep := func(ft tasks.Task) error {
		if ft == nil {
			return nil
		}
		followups = append(followups, ft)
		return nil
	}

	step0RunErr, step0PopErr := o.execTaskInScope(step0Ctx, st, rootOp, stack, rootScope, flowID, rootOpID, addFlowStep)

	step0Err := step0RunErr
	if step0Err == nil {
		step0Err = step0PopErr
	}
	if rootOp != nil {
		cancelStatus := o.getCancelStatus(registeredOpID)
		finalErr := o.suppressRetryOnCancel(flowCtx, step0Err, cancelStatus)
		// Persist rootOp (including SnapshotId) and close its log BEFORE draining followups.
		o.finalizeOp(step0Ctx, rootOp, finalErr, cancelStatus)
		step0Err = finalErr
	}
	closeRootLogAndRegistration()

	var followupErr error
	if step0RunErr == nil && flowCtx.Err() == nil {
		for i := 0; i < len(followups); i++ {
			if flowCtx.Err() != nil {
				break
			}
			err := o.runFollowupStep(flowCtx, stack, followups[i], flowID, rootOpID, addFlowStep)
			if err != nil {
				if followupErr == nil {
					followupErr = err
				}
				if errors.Is(err, tasks.TaskCancelledError{}) {
					break
				}
			}
		}
	}

	flowRes := tasks.ScopeResult{}
	if step0Err != nil {
		flowRes.Status = tasks.ClassifyScopeError(flowCtx, step0Err)
		flowRes.Err = step0Err
	} else if followupErr != nil {
		flowRes.Status = tasks.ClassifyScopeError(flowCtx, followupErr)
		flowRes.Err = followupErr
	}
	flowPopErr := flowFrame.Pop(flowCtx, flowRes)

	switch {
	case step0Err != nil:
		return step0Err
	case followupErr != nil:
		return followupErr
	default:
		return flowPopErr
	}
}

func (o *Orchestrator) execTaskInScope(
	ctx context.Context,
	st *tasks.ScheduledTask,
	op *v1.Operation,
	stack *ScopeStack,
	scope v1.Hook_Scope,
	flowID int64,
	parentOpID int64,
	addFlowStep func(tasks.Task) error,
) (runErr error, popErr error) {
	if flowID == 0 {
		flowID = op.GetFlowId()
	}
	if parentOpID == 0 {
		parentOpID = op.GetId()
	}
	frame, pushErr := stack.Push(ctx, scopeSpec{
		Scope:        scope,
		TaskName:     st.Task.Name(),
		RepoID:       st.Task.RepoID(),
		FallbackRepo: st.Task.Repo(),
		PlanID:       st.Task.PlanID(),
		FlowID:       flowID,
		ParentOpID:   parentOpID,
		StartedAt:    o.curTime(),
	})
	if pushErr != nil {
		return pushErr, nil
	}

	start := time.Now()
	runner := newTaskRunnerImpl(o, st.Task, op)
	runner.stack = stack
	runner.addFlowStep = addFlowStep
	runner.reportOutcome = frame.reportOutcome
	runErr = st.Task.Run(ctx, *st, runner)
	logAndRecordTaskResult(ctx, runner, st.Task, start, runErr)
	popErr = frame.Pop(ctx, tasks.ScopeResult{Err: runErr})
	return runErr, popErr
}

func (o *Orchestrator) execTaskUnscoped(ctx context.Context, st *tasks.ScheduledTask, op *v1.Operation, addFlowStep func(tasks.Task) error) error {
	runner := newTaskRunnerImpl(o, st.Task, op)
	runner.addFlowStep = addFlowStep
	start := time.Now()
	err := st.Task.Run(ctx, *st, runner)
	logAndRecordTaskResult(ctx, runner, st.Task, start, err)
	return err
}

func (o *Orchestrator) runFollowupStep(
	flowCtx context.Context,
	stack *ScopeStack,
	ft tasks.Task,
	flowID int64,
	rootOpID int64,
	addFlowStep func(tasks.Task) error,
) error {
	stepSt, err := o.createScheduledTaskForFollowup(ft, o.curTime(), flowID)
	if err != nil {
		return fmt.Errorf("create followup task %q: %w", ft.Name(), err)
	}
	if stepSt.Eq(tasks.NeverScheduledTask) {
		return nil
	}
	var stepOriginalOp *v1.Operation
	if stepSt.Op != nil {
		stepOriginalOp = proto.Clone(stepSt.Op).(*v1.Operation)
	}

	stepScope, _, hasTask := spec.TaskTypeScope(ft.Type())
	if !hasTask || shouldSkipTaskScope(o, ft) {
		return o.runSingleOp(flowCtx, &stepSt, 0, nil, addFlowStep)
	}

	parentOpID := rootOpID
	if stepSt.Op != nil && stepSt.Op.Id != 0 {
		parentOpID = stepSt.Op.Id
	}

	stepErr := o.runSingleOpWithScope(flowCtx, &stepSt, 0, nil, stack, stepScope, flowID, parentOpID, addFlowStep)
	var retryErr *tasks.TaskRetryError
	if errors.As(stepErr, &retryErr) {
		o.mu.Lock()
		valid := o.OpLog == nil || validateTaskForConfig(ft, o.config, o.pendingRepos) == nil
		canRetry := !o.stopped && flowCtx.Err() == nil && valid
		if canRetry {
			o.retryEntryLocked(&scheduledEntry{
				ScheduledTask: stepSt,
				priority:      tasks.TaskPriorityDefault,
				originalOp:    stepOriginalOp,
			}, retryErr)
		} else {
			_ = o.cancelOp(stepSt.Op, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, nil)
		}
		o.mu.Unlock()
		if !canRetry {
			return fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, retryErr)
		}
		return nil
	}
	return stepErr
}

func logAndRecordTaskResult(ctx context.Context, runner *taskRunnerImpl, t tasks.Task, start time.Time, err error) {
	if err != nil {
		runner.Logger(ctx).Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		runner.Logger(ctx).Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(t.RepoID(), t.PlanID(), t.Type(), time.Since(start).Seconds(), taskMetricStatus(ctx, err))
}
