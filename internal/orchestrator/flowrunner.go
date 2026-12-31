package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// RunTask executes a task attempt directly without scheduler-managed retries.
func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	entry := scheduledEntry{ScheduledTask: st}
	return o.runEntry(parentCtx, &entry, false)
}

func (o *Orchestrator) runEntry(parentCtx context.Context, entry *scheduledEntry, allowRetry bool) error {
	tok := entry.cancel
	if tok == nil {
		tok = o.cancels.NewToken()
		tok.Bind(entry.Op.GetId())
		defer tok.Release()
	}
	flowCtx, detach := tok.WithContext(parentCtx)
	defer detach()

	// Capture the clean pre-attempt-1 operation snapshot for all retrying tasks.
	if allowRetry && entry.retryCount == 0 && entry.originalOp == nil && entry.Op != nil {
		entry.originalOp = proto.Clone(entry.Op).(*v1.Operation)
	}

	if entry.flow != nil || entry.root().Task.Scope() != v1.Hook_SCOPE_UNSPECIFIED {
		return o.runFlow(parentCtx, flowCtx, entry, tok, allowRetry)
	}

	sess, err := o.startTaskSession(flowCtx, &entry.ScheduledTask, entry.retryCount, entry.originalOp, tok)
	if err != nil {
		return err
	}
	defer func() {
		if !sess.closed {
			_ = sess.FinishTask(errors.New("task panicked"), false)
		}
	}()
	runner := newTaskRunnerImpl(o, entry.Task, sess.Op())
	return sess.FinishTask(entry.Task.Run(sess.Ctx(), entry.ScheduledTask, runner), allowRetry)
}

func (o *Orchestrator) startTaskSession(flowCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation, tok *cancelToken) (*opSession, error) {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	if cancelStatusFromContext(flowCtx) == v1.OperationStatus_STATUS_UNKNOWN {
		if o.OpLog != nil && st.Op != nil && st.Op.Id == 0 {
			o.mu.Lock()
			if err := o.persistNewOpLocked(st.Op); err != nil {
				o.mu.Unlock()
				return nil, fmt.Errorf("add operation to oplog: %w", err)
			}
			tok.Bind(st.Op.Id)
			o.mu.Unlock()
		}
		if retryCount > 0 && st.Op != nil {
			st.Op = o.prepareOperationForRetry(st.Op, originalOp, retryCount)
		}
	}

	sess, err := o.startOpSession(flowCtx, opSessionConfig{
		TaskName:    st.Task.Name(),
		TaskType:    st.Task.Type(),
		RepoID:      st.Task.RepoID(),
		PlanID:      st.Task.PlanID(),
		Op:          st.Op,
		ForceUpdate: retryCount > 0,
	})
	if err != nil {
		return nil, err
	}
	// Sync st.Op so entry.Op points at the freshly cloned operation on retries.
	st.Op = sess.Op()
	return sess, nil
}

func (o *Orchestrator) execFlowStep(
	sess *opSession,
	st *tasks.ScheduledTask,
	stack *ScopeStack,
	flowID int64,
	parentOpID int64,
	addFlowStep func(tasks.Task) error,
) error {
	runner := newTaskRunnerImpl(o, st.Task, sess.Op())
	runner.addFlowStep = addFlowStep

	var frame *ScopeFrame
	if scope := st.Task.Scope(); scope != v1.Hook_SCOPE_UNSPECIFIED {
		var pushErr error
		frame, pushErr = stack.Push(sess.Ctx(), scopeSpec{
			Scope:        scope,
			TaskName:     st.Task.Name(),
			RepoID:       st.Task.RepoID(),
			FallbackRepo: st.Task.Repo(),
			PlanID:       st.Task.PlanID(),
			FlowID:       flowID,
			ParentOpID:   parentOpID,
		})
		if pushErr != nil {
			return pushErr
		}
		defer func() {
			if !frame.popped {
				_ = frame.Pop(sess.Ctx(), tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: errors.New("task panicked")})
			}
		}()
		runner.stack = stack
		runner.reportOutcome = frame.reportOutcome
	}

	runErr := st.Task.Run(sess.Ctx(), *st, runner)
	var popErr error
	if frame != nil {
		popErr = frame.Pop(sess.Ctx(), tasks.ScopeResult{Err: runErr})
	}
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
	defer func() {
		if !flowFrame.popped {
			_ = flowFrame.Pop(flowCtx, tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: errors.New("flow panicked")})
		}
	}()

	var (
		stepErr          error
		stepCtx          context.Context
		stepCancelStatus v1.OperationStatus
	)
	for {
		var added []tasks.Task
		addFlowStep := func(ft tasks.Task) error {
			if ft != nil {
				added = append(added, ft)
			}
			return nil
		}

		err := o.execFlowStep(curSess, &entry.ScheduledTask, stack, flowID, effectiveParentOpID(entry.Op, root.Op), addFlowStep)
		if err != nil {
			// Snapshot cancel state at step exit so a late cancel during slow
			// flowFrame.Pop cannot rewrite a completed failure into a cancel.
			stepCtx = curSess.Ctx()
			if stepCtx.Err() == nil {
				stepCtx = context.WithoutCancel(stepCtx)
			} else {
				stepCancelStatus = cancelStatusFromContext(stepCtx)
				err = suppressRetryOnCancel(stepCtx, err, stepCancelStatus)
			}
			stepErr = err
			break
		}
		_ = curSess.FinishTask(nil, allowRetry)

		// Commit follow-ups and snapshot priorRes strictly after stepErr == nil so
		// failed/retrying attempts never poison priorRes or allocate entry.flow.
		if len(added) > 0 && entry.flow == nil {
			entry.flow = &flowContinuation{root: entry.ScheduledTask}
		}
		if entry.flow != nil {
			entry.flow.priorRes = flowFrame.result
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

	classifyCtx := flowCtx
	if stepCtx != nil {
		classifyCtx = stepCtx
	}
	flowPopErr := flowFrame.Pop(flowCtx, tasks.ScopeResult{
		Status: tasks.ClassifyScopeError(classifyCtx, stepErr),
		Err:    stepErr,
	})
	finalErr := combineUnwindErr(stepErr, flowPopErr)

	if curSess != nil && !curSess.closed {
		var retryErr *tasks.TaskRetryError
		if allowRetry && errors.As(finalErr, &retryErr) && curSess.Ctx().Err() != nil {
			finalErr = curSess.FinishTask(finalErr, allowRetry)
		} else {
			curSess.finish(stepCtx, finalErr, stepCancelStatus, allowRetry)
		}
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
	if err := flowCtx.Err(); err != nil {
		st := tok.Status()
		if st == v1.OperationStatus_STATUS_UNKNOWN {
			st = cancelStatusFromContext(flowCtx)
		}
		if st != v1.OperationStatus_STATUS_UNKNOWN {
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
