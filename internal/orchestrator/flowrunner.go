package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type scopedExecOpts struct {
	stack       *ScopeStack
	scope       v1.Hook_Scope
	flowID      int64
	parentOpID  int64
	addFlowStep func(tasks.Task) error
}

// RunTask executes a task attempt directly without scheduler-managed retries.
func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	entry := scheduledEntry{ScheduledTask: st}
	return o.runEntry(parentCtx, &entry, false)
}

func (o *Orchestrator) runEntry(parentCtx context.Context, entry *scheduledEntry, allowRetry bool) error {
	tok := entry.cancel
	var cleanup func()
	if tok == nil {
		tok = o.cancels.NewToken()
		initialOpID := entry.Op.GetId()
		tok.Bind(initialOpID)
		cleanup = func() {
			tok.Unbind(entry.Op.GetId())
			if initialOpID != entry.Op.GetId() {
				tok.Unbind(initialOpID)
			}
		}
	}
	flowCtx, detach := tok.WithContext(parentCtx)
	defer func() {
		detach()
		if cleanup != nil {
			cleanup()
		}
	}()

	// Capture the clean pre-attempt-1 operation snapshot for all retrying tasks
	// (both flow and non-flow, e.g. run_command).
	if allowRetry && entry.retryCount == 0 && entry.originalOp == nil && entry.Op != nil {
		entry.originalOp = proto.Clone(entry.Op).(*v1.Operation)
	}

	scope, hasFlow, hasTask := spec.TaskTypeScope(entry.root().Task.Type())
	if entry.flow != nil || (hasFlow && hasTask) {
		return o.runFlow(parentCtx, flowCtx, entry, tok, allowRetry)
	}

	sess, err := o.startTaskSession(flowCtx, &entry.ScheduledTask, entry.retryCount, entry.originalOp, tok)
	if err != nil {
		return err
	}
	var stack *ScopeStack
	if hasTask {
		stack = newScopeStack(o, parentCtx)
	}
	stepErr := o.execScopedTask(sess, &entry.ScheduledTask, scopedExecOpts{
		stack:      stack,
		scope:      scope,
		flowID:     entry.Op.GetFlowId(),
		parentOpID: entry.Op.GetId(),
	})
	return sess.FinishTask(stepErr, allowRetry)
}

func (o *Orchestrator) startTaskSession(flowCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation, tok *cancelToken) (*opSession, error) {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	if o != nil && o.OpLog != nil && st.Op != nil && st.Op.Id == 0 {
		o.mu.Lock()
		st.Op.UnixTimeStartMs = o.curTime().UnixMilli()
		if st.Op.Status == v1.OperationStatus_STATUS_PENDING || st.Op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			st.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
		if err := o.OpLog.Add(st.Op); err != nil {
			o.mu.Unlock()
			return nil, fmt.Errorf("add operation to oplog: %w", err)
		}
		tok.Bind(st.Op.Id)
		o.mu.Unlock()
	}

	var beforeStart func(*v1.Operation) *v1.Operation
	if retryCount > 0 {
		beforeStart = func(op *v1.Operation) *v1.Operation {
			return o.prepareOperationForRetry(op, originalOp, retryCount)
		}
	}
	sess, err := startOpSession(o, flowCtx, opSessionConfig{
		TaskName:    st.Task.Name(),
		TaskType:    st.Task.Type(),
		RepoID:      st.Task.RepoID(),
		PlanID:      st.Task.PlanID(),
		Op:          st.Op,
		BeforeStart: beforeStart,
	})
	if err != nil {
		return nil, err
	}
	// Sync st.Op so entry.Op points at the freshly cloned operation on retries.
	st.Op = sess.Op()
	return sess, nil
}

func (o *Orchestrator) execScopedTask(sess *opSession, st *tasks.ScheduledTask, opts scopedExecOpts) error {
	finished := false
	var frame *ScopeFrame
	defer func() {
		if !finished {
			panicErr := errors.New("task panicked")
			if frame != nil {
				_ = frame.Pop(sess.Ctx(), tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: panicErr})
			}
			_ = sess.FinishTask(panicErr, false)
		}
	}()

	runner := newTaskRunnerImpl(o, st.Task, sess.Op())
	runner.addFlowStep = opts.addFlowStep

	if opts.stack != nil && opts.scope != v1.Hook_SCOPE_UNSPECIFIED {
		var pushErr error
		frame, pushErr = opts.stack.Push(sess.Ctx(), scopeSpec{
			Scope:        opts.scope,
			TaskName:     st.Task.Name(),
			RepoID:       st.Task.RepoID(),
			FallbackRepo: st.Task.Repo(),
			PlanID:       st.Task.PlanID(),
			FlowID:       opts.flowID,
			ParentOpID:   opts.parentOpID,
		})
		if pushErr != nil {
			finished = true
			return pushErr
		}
		runner.stack = opts.stack
		runner.reportOutcome = frame.reportOutcome
	}

	runErr := st.Task.Run(sess.Ctx(), *st, runner)
	var popErr error
	if frame != nil {
		popErr = frame.Pop(sess.Ctx(), tasks.ScopeResult{Err: runErr})
		frame = nil
	}
	finished = true
	return combineUnwindErr(runErr, popErr)
}

func effectiveParentOpID(op, rootOp *v1.Operation) int64 {
	if id := op.GetId(); id != 0 {
		return id
	}
	return rootOp.GetId()
}

func (o *Orchestrator) runFlow(parentCtx context.Context, flowCtx context.Context, entry *scheduledEntry, tok *cancelToken, allowRetry bool) error {
	zap.L().Info("running flow", zap.String("task", entry.Task.Name()), zap.String("runAt", entry.RunAt.Format(time.RFC3339)))

	var curSess *opSession
	defer func() {
		if curSess != nil && !curSess.closed {
			_ = curSess.FinishTask(errors.New("flow panicked"), false)
		}
	}()

	var err error
	curSess, err = o.startTaskSession(flowCtx, &entry.ScheduledTask, entry.retryCount, entry.originalOp, tok)
	if err != nil {
		return err
	}

	root := entry.root()
	flowID := root.Op.GetFlowId()
	flowParentOpID := effectiveParentOpID(entry.Op, root.Op)
	var initialRes tasks.ScopeResult
	if entry.flow != nil {
		initialRes = entry.flow.priorRes
	}

	// Build ScopeStack on parentCtx (not flowCtx) so user cancellation of the flow
	// still lets exit/teardown hooks run to completion.
	stack := newScopeStack(o, parentCtx)
	flowFrame, err := stack.Push(flowCtx, scopeSpec{
		Scope:         v1.Hook_SCOPE_FLOW,
		TaskName:      root.Task.Name(),
		RepoID:        root.Task.RepoID(),
		FallbackRepo:  root.Task.Repo(),
		PlanID:        root.Task.PlanID(),
		FlowID:        flowID,
		ParentOpID:    flowParentOpID,
		InitialResult: initialRes,
	})
	if err != nil {
		return curSess.FinishTask(err, allowRetry)
	}
	flowPopped := false
	defer func() {
		if !flowPopped {
			_ = flowFrame.Pop(flowCtx, tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: errors.New("flow panicked")})
		}
	}()

	var stepErr error
	for {
		var added []tasks.Task
		addFlowStep := func(ft tasks.Task) error {
			if ft != nil {
				added = append(added, ft)
			}
			return nil
		}

		stepScope, _, hasTask := spec.TaskTypeScope(entry.Task.Type())
		var stepStack *ScopeStack
		if hasTask {
			stepStack = stack
		}
		stepParentOpID := effectiveParentOpID(entry.Op, root.Op)

		err := o.execScopedTask(curSess, &entry.ScheduledTask, scopedExecOpts{
			stack:       stepStack,
			scope:       stepScope,
			flowID:      flowID,
			parentOpID:  stepParentOpID,
			addFlowStep: addFlowStep,
		})
		stepErr = curSess.FinishTask(err, allowRetry)
		if stepErr != nil {
			break
		}

		// Commit follow-ups and snapshot priorRes strictly after stepErr == nil so
		// failed/retrying attempts never poison priorRes or allocate entry.flow.
		if len(added) > 0 && entry.flow == nil {
			entry.flow = &flowContinuation{root: entry.ScheduledTask}
		}
		if entry.flow != nil {
			entry.flow.priorRes = flowFrame.childResult
			entry.flow.steps = append(entry.flow.steps, added...)
		}
		if entry.flow == nil || len(entry.flow.steps) == 0 {
			break
		}

		advanced, advErr := o.advanceFlowStep(flowCtx, entry, flowID, tok, allowRetry)
		if advErr != nil {
			stepErr = advErr
			break
		}
		if !advanced {
			break
		}

		curSess, err = o.startTaskSession(flowCtx, &entry.ScheduledTask, entry.retryCount, entry.originalOp, tok)
		if err != nil {
			stepErr = err
			break
		}
	}

	flowPopped = true
	flowPopErr := flowFrame.Pop(flowCtx, tasks.ScopeResult{
		Status: tasks.ClassifyScopeError(flowCtx, stepErr),
		Err:    stepErr,
	})
	finalErr := combineUnwindErr(stepErr, flowPopErr)

	var origRetry, finalRetry *tasks.TaskRetryError
	if allowRetry && entry.Op != nil && entry.Op.Status == v1.OperationStatus_STATUS_PENDING &&
		errors.As(stepErr, &origRetry) && !errors.As(finalErr, &finalRetry) {
		if entry.Op.DisplayMessage == stepErr.Error() {
			entry.Op.DisplayMessage = ""
		} else {
			entry.Op.DisplayMessage = strings.TrimPrefix(entry.Op.DisplayMessage, stepErr.Error()+"\n\n")
		}
		o.finalizeOp(flowCtx, entry.Op, finalErr, cancelStatusFromContext(flowCtx), false)
	}
	return finalErr
}

func (o *Orchestrator) advanceFlowStep(flowCtx context.Context, entry *scheduledEntry, flowID int64, tok *cancelToken, allowRetry bool) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	tok.Unbind(entry.Op.GetId())
	if allowRetry && o.stopped {
		return false, fmt.Errorf("%w: %w", newTaskCancelledError(v1.OperationStatus_STATUS_SYSTEM_CANCELLED), ErrOrchestratorStopped)
	}
	if st := tok.Status(); st != v1.OperationStatus_STATUS_UNKNOWN {
		return false, fmt.Errorf("%w: %w", newTaskCancelledError(st), context.Canceled)
	}
	if err := flowCtx.Err(); err != nil {
		if st := cancelStatusFromContext(flowCtx); st != v1.OperationStatus_STATUS_UNKNOWN {
			return false, fmt.Errorf("%w: %w", newTaskCancelledError(st), context.Canceled)
		}
		return false, err
	}

	for len(entry.flow.steps) > 0 {
		nextTask := entry.flow.steps[0]
		entry.flow.steps[0] = nil
		entry.flow.steps = entry.flow.steps[1:]

		st, err := o.createScheduledTaskLocked(nextTask, o.curTime(), flowID, time.Time{}, tok)
		if err != nil {
			entry.Op = nil
			return false, fmt.Errorf("create followup task %q: %w", nextTask.Name(), err)
		}
		if st.Eq(tasks.NeverScheduledTask) {
			continue
		}
		entry.ScheduledTask = st
		entry.retryCount = 0
		entry.originalOp = nil
		if allowRetry && st.Op != nil {
			entry.originalOp = proto.Clone(st.Op).(*v1.Operation)
		}
		return true, nil
	}
	return false, nil
}
