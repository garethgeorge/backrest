package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

func (o *Orchestrator) shouldSkipTaskScope(t tasks.Task) bool {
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

func (o *Orchestrator) effectiveTaskScope(t tasks.Task) (scope v1.Hook_Scope, hasFlow bool, hasTask bool) {
	if o.shouldSkipTaskScope(t) {
		return v1.Hook_SCOPE_UNSPECIFIED, false, false
	}
	return spec.TaskTypeScope(t.Type())
}

// RunTask executes a task attempt, routing flow-participating tasks through runFlow,
// task-only tasks through a single SCOPE_TASK frame, and internal tasks unscoped.
func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	return o.runTask(parentCtx, &st, 0, nil)
}

func (o *Orchestrator) runTask(parentCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation) error {
	scope, hasFlow, hasTask := o.effectiveTaskScope(st.Task)
	switch {
	case hasFlow && hasTask:
		return o.runFlow(parentCtx, st, retryCount, originalOp, scope)
	case hasTask:
		return o.runTaskOp(parentCtx, st, retryCount, originalOp, newScopeStack(o, parentCtx), scope, 0, 0, nil)
	default:
		return o.runTaskOp(parentCtx, st, retryCount, originalOp, nil, v1.Hook_SCOPE_UNSPECIFIED, 0, 0, nil)
	}
}

func (o *Orchestrator) runTaskOp(
	parentCtx context.Context,
	st *tasks.ScheduledTask,
	retryCount int,
	originalOp *v1.Operation,
	stack *ScopeStack,
	scope v1.Hook_Scope,
	flowID int64,
	parentOpID int64,
	addFlowStep func(tasks.Task) error,
) error {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	sess, err := startOpSession(o, parentCtx, st, opSessionOpts{
		retryCount:         retryCount,
		originalOp:         originalOp,
		normalizeCancelErr: true,
	})
	if err != nil {
		return err
	}
	defer sess.Close()

	runErr, popErr := o.execTask(sess.Ctx(), st, sess.Op(), stack, scope, flowID, parentOpID, addFlowStep)
	if runErr != nil {
		err = runErr
	} else {
		err = popErr
	}
	return sess.Finish(err)
}

func (o *Orchestrator) runFlow(parentCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation, rootScope v1.Hook_Scope) error {
	zap.L().Info("running flow", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	rootSess, err := startOpSession(o, parentCtx, st, opSessionOpts{
		retryCount:         retryCount,
		originalOp:         originalOp,
		normalizeCancelErr: true,
	})
	if err != nil {
		return err
	}
	defer rootSess.Close()

	rootOpID := rootSess.Op().GetId()
	flowID := rootSess.Op().GetFlowId()
	step0Ctx := rootSess.Ctx()

	flowCtx, flowCancel := context.WithCancel(parentCtx)
	defer flowCancel()
	stopStep0Watch := context.AfterFunc(step0Ctx, flowCancel)
	if step0Ctx.Err() != nil {
		flowCancel()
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
	})
	if err != nil {
		stopStep0Watch()
		return rootSess.Finish(err)
	}
	defer func() {
		_ = flowFrame.Pop(parentCtx, tasks.ScopeResult{})
	}()

	var followups []tasks.Task
	addFlowStep := func(ft tasks.Task) error {
		if ft != nil {
			followups = append(followups, ft)
		}
		return nil
	}

	step0RunErr, step0PopErr := o.execTask(step0Ctx, st, rootSess.Op(), stack, rootScope, flowID, rootOpID, addFlowStep)
	step0Err := step0RunErr
	if step0Err == nil {
		step0Err = step0PopErr
	}

	// Capture root cancellation before Finish cancels rootSess.ctx so cancelling
	// rootOp right as step 0 returned nil still prevents follow-ups from starting,
	// while normal step 0 completion leaves flowCtx alive for follow-up steps.
	rootCancelled := step0Ctx.Err() != nil
	stopStep0Watch()
	if rootCancelled {
		flowCancel()
	}
	// Persist rootOp (including SnapshotId) and close its log BEFORE draining followups.
	step0Err = rootSess.Finish(step0Err)

	var followupErr error
	if step0RunErr == nil && !rootCancelled && parentCtx.Err() == nil {
		for i := 0; i < len(followups); i++ {
			if parentCtx.Err() != nil {
				break
			}
			err := o.runFollowupStep(parentCtx, stack, followups[i], flowID, rootOpID, addFlowStep)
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
		flowRes.Status = tasks.ClassifyScopeError(parentCtx, step0Err)
		flowRes.Err = step0Err
	} else if followupErr != nil {
		flowRes.Status = tasks.ClassifyScopeError(parentCtx, followupErr)
		flowRes.Err = followupErr
	}
	flowPopErr := flowFrame.Pop(parentCtx, flowRes)

	switch {
	case step0Err != nil:
		return step0Err
	case followupErr != nil:
		return followupErr
	default:
		return flowPopErr
	}
}

func (o *Orchestrator) execTask(
	ctx context.Context,
	st *tasks.ScheduledTask,
	op *v1.Operation,
	stack *ScopeStack,
	scope v1.Hook_Scope,
	flowID int64,
	parentOpID int64,
	addFlowStep func(tasks.Task) error,
) (runErr error, popErr error) {
	runner := newTaskRunnerImpl(o, st.Task, op)
	runner.addFlowStep = addFlowStep

	var frame *ScopeFrame
	if stack != nil && scope != v1.Hook_SCOPE_UNSPECIFIED {
		if flowID == 0 {
			flowID = op.GetFlowId()
		}
		if parentOpID == 0 {
			parentOpID = op.GetId()
		}
		var pushErr error
		frame, pushErr = stack.Push(ctx, scopeSpec{
			Scope:        scope,
			TaskName:     st.Task.Name(),
			RepoID:       st.Task.RepoID(),
			FallbackRepo: st.Task.Repo(),
			PlanID:       st.Task.PlanID(),
			FlowID:       flowID,
			ParentOpID:   parentOpID,
		})
		if pushErr != nil {
			return pushErr, nil
		}
		runner.stack = stack
		runner.reportOutcome = frame.reportOutcome
		defer func() {
			if frame != nil {
				popErr = frame.Pop(ctx, tasks.ScopeResult{Err: runErr})
			}
		}()
	}

	start := time.Now()
	runErr = st.Task.Run(ctx, *st, runner)
	logAndRecordTaskResult(ctx, runner.Logger(ctx), st.Task, start, runErr)
	if frame != nil {
		popErr = frame.Pop(ctx, tasks.ScopeResult{Err: runErr})
		frame = nil
	}
	return runErr, popErr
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

	stepScope, _, hasTask := o.effectiveTaskScope(ft)
	var stepStack *ScopeStack
	var parentOpID int64
	if hasTask {
		stepStack = stack
		parentOpID = rootOpID
		if stepSt.Op != nil && stepSt.Op.Id != 0 {
			parentOpID = stepSt.Op.Id
		}
	} else {
		stepScope = v1.Hook_SCOPE_UNSPECIFIED
	}

	stepErr := o.runTaskOp(flowCtx, &stepSt, 0, nil, stepStack, stepScope, flowID, parentOpID, addFlowStep)
	var retryErr *tasks.TaskRetryError
	if errors.As(stepErr, &retryErr) {
		entry := &scheduledEntry{
			ScheduledTask: stepSt,
			priority:      tasks.TaskPriorityDefault,
			originalOp:    stepOriginalOp,
		}
		if !o.scheduleRetryOrCancel(flowCtx, entry, retryErr) {
			return fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, retryErr)
		}
		return nil
	}
	return stepErr
}
