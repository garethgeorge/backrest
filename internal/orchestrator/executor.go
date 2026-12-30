package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// CreateUnscheduledTask asks t for its next scheduled execution at curTime and
// persists any produced operation as STATUS_PENDING without enqueuing it.
func (o *Orchestrator) CreateUnscheduledTask(t tasks.Task, curTime time.Time) (tasks.ScheduledTask, error) {
	return o.createScheduledTask(t, curTime)
}

func (o *Orchestrator) createScheduledTask(t tasks.Task, curTime time.Time) (tasks.ScheduledTask, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.createScheduledTaskLocked(t, curTime, 0, false, time.Time{})
}

func (o *Orchestrator) createScheduledTaskForFollowup(t tasks.Task, curTime time.Time, defaultFlowID int64) (tasks.ScheduledTask, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.createScheduledTaskLocked(t, curTime, defaultFlowID, true, time.Time{})
}

// createScheduledTaskLocked computes t's next run and persists its pending
// operation. Caller must hold o.mu; t.Next reads o.config and o.pausedPlans
// directly via lockedScheduleContext without cloning o.config or re-acquiring o.mu.
func (o *Orchestrator) createScheduledTaskLocked(t tasks.Task, curTime time.Time, defaultFlowID int64, registerActive bool, rescheduleAfter time.Time) (tasks.ScheduledTask, error) {
	nextRun, err := t.Next(curTime, lockedScheduleContext{o: o, t: t, rescheduleAfter: rescheduleAfter})
	if err != nil {
		return tasks.NeverScheduledTask, fmt.Errorf("finding run time for task %q: %w", t.Name(), err)
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		return tasks.NeverScheduledTask, nil
	}
	nextRun.Task = t

	if nextRun.Op != nil {
		cfg, err := o.effectiveConfigLocked()
		if err != nil {
			return tasks.NeverScheduledTask, fmt.Errorf("get config for task %q: %w", t.Name(), err)
		}
		nextRun.Op.InstanceId = cfg.GetInstance()
		nextRun.Op.PlanId = t.PlanID()
		nextRun.Op.RepoId = t.Repo().GetId()
		nextRun.Op.RepoGuid = t.Repo().GetGuid()
		nextRun.Op.Status = v1.OperationStatus_STATUS_PENDING
		nextRun.Op.UnixTimeStartMs = nextRun.RunAt.UnixMilli()
		if nextRun.Op.FlowId == 0 && defaultFlowID != 0 {
			nextRun.Op.FlowId = defaultFlowID
		}

		if o.OpLog != nil {
			if err := o.OpLog.Add(nextRun.Op); err != nil {
				return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
			}
		}
		if registerActive && nextRun.Op.Id != 0 {
			if o.activeOps == nil {
				o.activeOps = make(map[int64]*activeOp)
			}
			o.activeOps[nextRun.Op.Id] = &activeOp{fromQueue: false}
		}
	}
	return nextRun, nil
}

// RunTask executes a task attempt, routing flow-participating tasks through FlowRunner,
// task-only tasks through a single SCOPE_TASK frame, and internal tasks directly.
func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	return o.runTask(parentCtx, &st, 0, nil)
}

func (o *Orchestrator) runTask(parentCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation) error {
	scope, hasFlow, hasTask := spec.TaskTypeScope(st.Task.Type())
	switch {
	case hasFlow && hasTask:
		return o.runFlow(parentCtx, st, retryCount, originalOp, scope)
	case hasTask:
		return o.runTaskWithScopeOnly(parentCtx, st, retryCount, originalOp, scope)
	default:
		return o.runSingleOp(parentCtx, st, retryCount, originalOp, nil)
	}
}

func (o *Orchestrator) runSingleOp(parentCtx context.Context, st *tasks.ScheduledTask, retryCount int, originalOp *v1.Operation, addFlowStep func(tasks.Task) error) error {
	return o.runSingleOpWithScope(parentCtx, st, retryCount, originalOp, nil, v1.Hook_SCOPE_UNSPECIFIED, 0, 0, addFlowStep)
}

func (o *Orchestrator) runSingleOpWithScope(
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

	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	op, logWriter, registeredOpID, earlyCancelled, earlyErr := o.beginOpExecution(ctx, cancel, st, retryCount, originalOp)
	if earlyCancelled {
		return earlyErr
	}
	defer o.finishOpRegistration(registeredOpID, logWriter)

	ctx = contextWithOpLogWriter(ctx, logWriter)

	var err error
	if stack != nil && scope != v1.Hook_SCOPE_UNSPECIFIED {
		runErr, popErr := o.execTaskInScope(ctx, st, op, stack, scope, flowID, parentOpID, addFlowStep)
		if runErr != nil {
			err = runErr
		} else {
			err = popErr
		}
	} else {
		err = o.execTaskUnscoped(ctx, st, op, addFlowStep)
	}

	if op != nil {
		cancelStatus := o.getCancelStatus(registeredOpID)
		if st.Task.Type() != tasks.TaskTypeHook {
			err = o.suppressRetryOnCancel(ctx, err, cancelStatus)
		}
		o.finalizeOp(ctx, op, err, cancelStatus)
	}
	return err
}

func contextWithOpLogWriter(ctx context.Context, logWriter io.WriteCloser) context.Context {
	if logWriter != nil {
		return logging.ContextWithWriter(ctx, logWriter)
	}
	return logging.ContextWithWriter(ctx, io.Discard)
}

func (o *Orchestrator) beginOpExecution(
	ctx context.Context,
	cancel context.CancelFunc,
	st *tasks.ScheduledTask,
	retryCount int,
	originalOp *v1.Operation,
) (op *v1.Operation, logWriter io.WriteCloser, registeredOpID int64, earlyCancelled bool, earlyErr error) {
	op = st.Op
	if op == nil {
		return nil, nil, 0, false, nil
	}

	startTimeMs := o.curTime().UnixMilli()
	added := false
	if retryCount == 0 {
		op.UnixTimeStartMs = startTimeMs
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
	}

	// Persist unpersisted operations before registering cancellation or
	// attaching live logs so both are keyed by the assigned op.Id.
	if op.Id == 0 && o.OpLog != nil {
		if err := o.OpLog.Add(op); err != nil {
			zap.S().Errorf("failed to add operation to oplog: %v", err)
		} else {
			added = true
		}
	}

	if op.Id != 0 {
		registeredOpID = op.Id
		o.mu.Lock()
		if o.activeOps == nil {
			o.activeOps = make(map[int64]*activeOp)
		}
		ao := o.activeOps[registeredOpID]
		if ao == nil {
			ao = &activeOp{fromQueue: false}
			o.activeOps[registeredOpID] = ao
		}
		if ao.cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
			cancelStatus := ao.cancelStatus
			if !ao.fromQueue {
				delete(o.activeOps, registeredOpID)
			}
			o.mu.Unlock()
			cancel()
			cancelErr := fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, context.Canceled)
			o.finalizeOp(ctx, op, cancelErr, cancelStatus)
			return op, nil, registeredOpID, true, cancelErr
		}
		ao.cancel = cancel
		o.mu.Unlock()
	}

	if retryCount > 0 {
		op = o.prepareOperationForRetry(op, originalOp, retryCount)
		st.Op = op
		op.UnixTimeStartMs = startTimeMs
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
	}

	if o.logStore != nil {
		logID := "t-" + uuid.New().String()
		var err error
		logWriter, err = o.logStore.Create(logID, op.Id, defaultTaskLogDuration)
		if err != nil {
			zap.S().Errorf("failed to create live log writer: %v", err)
		} else {
			op.Logref = logID
		}
	}

	if o.OpLog != nil && op.Id != 0 && (!added || op.Logref != "") {
		if err := o.OpLog.Update(op); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
	return op, logWriter, registeredOpID, false, nil
}

func (o *Orchestrator) finishOpRegistration(registeredOpID int64, logWriter io.WriteCloser) {
	if registeredOpID != 0 {
		o.mu.Lock()
		if ao := o.activeOps[registeredOpID]; ao != nil {
			ao.cancel = nil
			if !ao.fromQueue {
				delete(o.activeOps, registeredOpID)
			}
		}
		o.mu.Unlock()
	}
	if logWriter != nil {
		if err := logWriter.Close(); err != nil {
			zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
		}
	}
}

func (o *Orchestrator) getCancelStatus(registeredOpID int64) v1.OperationStatus {
	if registeredOpID == 0 {
		return v1.OperationStatus_STATUS_UNKNOWN
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ao := o.activeOps[registeredOpID]; ao != nil {
		return ao.cancelStatus
	}
	return v1.OperationStatus_STATUS_UNKNOWN
}

func (o *Orchestrator) suppressRetryOnCancel(ctx context.Context, err error, cancelStatus v1.OperationStatus) error {
	// Normalize explicit cancellations to TaskCancelledError so callers (e.g.
	// runFlow) never misclassify a cancelled child op as ScopeStatusError or
	// re-enqueue a cancelled retry.
	if err != nil && cancelStatus != v1.OperationStatus_STATUS_UNKNOWN && errors.Is(ctx.Err(), context.Canceled) {
		var retryErr *tasks.TaskRetryError
		if errors.As(err, &retryErr) {
			return fmt.Errorf("%w: %v", tasks.TaskCancelledError{}, err)
		}
		if !errors.Is(err, tasks.TaskCancelledError{}) {
			return fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err)
		}
	}
	return err
}

// prepareOperationForRetry resets a retried task's operation to its pre-attempt-1
// snapshot, cleans up superseded logs and previous hook executions, and updates its
// display message before the next attempt runs.
func (o *Orchestrator) prepareOperationForRetry(op, originalOp *v1.Operation, retryCount int) *v1.Operation {
	if op == nil || retryCount == 0 {
		return op
	}

	if originalOp != nil {
		prevID := op.GetId()
		prevFlowID := op.GetFlowId()
		op = proto.Clone(originalOp).(*v1.Operation)
		if op.Id == 0 && prevID != 0 {
			op.Id = prevID
		}
		if op.FlowId == 0 && prevFlowID != 0 {
			op.FlowId = prevFlowID
		}
	}

	if o.logStore != nil && op.GetId() != 0 {
		if err := o.logStore.DeleteWithParent(op.Id); err != nil {
			zap.L().Warn("failed to delete superseded logs for retried operation", zap.Int64("op_id", op.Id), zap.Error(err))
		}
	}

	op.DisplayMessage = fmt.Sprintf("running after %d retries", retryCount)
	if o.OpLog == nil || op.Id == 0 {
		return op
	}

	var prevHookExecutionIDs []int64
	if err := o.OpLog.Query(oplog.Query{FlowID: &op.FlowId}, func(existing *v1.Operation) error {
		if hookOp, ok := existing.Op.(*v1.Operation_OperationRunHook); ok && hookOp.OperationRunHook.GetParentOp() == op.Id {
			prevHookExecutionIDs = append(prevHookExecutionIDs, existing.Id)
		}
		return nil
	}); err != nil {
		zap.L().Error("failed to collect previous hook execution IDs", zap.Error(err))
	}

	if len(prevHookExecutionIDs) > 0 {
		zap.S().Debugf("deleting previous hook execution IDs: %v", prevHookExecutionIDs)
		if err := o.OpLog.Delete(prevHookExecutionIDs...); err != nil {
			zap.L().Error("failed to delete previous hook execution IDs", zap.Error(err))
		}
	}

	return op
}

// markOpForRetryBackoff updates op in place so the last failed attempt's fields
// (Logref, payload OutputLogref, structured errors, etc.) remain inspectable
// during the backoff window. The op is reset from its pre-attempt-1 snapshot in
// prepareOperationForRetry right before the next attempt executes.
func (o *Orchestrator) markOpForRetryBackoff(op *v1.Operation, retryErr *tasks.TaskRetryError, retryCount int, nextRunAt time.Time, delay time.Duration) {
	if op == nil {
		return
	}
	op.Status = v1.OperationStatus_STATUS_PENDING
	op.UnixTimeStartMs = nextRunAt.UnixMilli()
	op.UnixTimeEndMs = 0
	if retryErr != nil && retryErr.Err != nil {
		op.DisplayMessage = fmt.Sprintf("%s\n\nwaiting for retry (attempt %d), next retry in %v", retryErr.Err.Error(), retryCount, delay)
	} else {
		op.DisplayMessage = fmt.Sprintf("waiting for retry, current backoff delay: %v", delay)
	}
	if o.OpLog != nil {
		if err := o.OpLog.Update(op); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
}

// cancelOp marks op with status, stamps its end time, prepends reason (if
// non-nil) to DisplayMessage, and persists the update.
func (o *Orchestrator) cancelOp(op *v1.Operation, status v1.OperationStatus, reason error) error {
	if op == nil || o.OpLog == nil {
		return nil
	}
	op.Status = status
	op.UnixTimeEndMs = o.curTime().UnixMilli()
	if reason != nil {
		if op.DisplayMessage != "" {
			op.DisplayMessage = reason.Error() + "\n\n" + op.DisplayMessage
		} else {
			op.DisplayMessage = reason.Error()
		}
	}
	return o.OpLog.Update(op)
}

func (o *Orchestrator) finalizeOp(ctx context.Context, op *v1.Operation, err error, cancelStatus v1.OperationStatus) {
	if err != nil {
		cancelRequested := cancelStatus != v1.OperationStatus_STATUS_UNKNOWN && ctx.Err() != nil

		var taskRetryError *tasks.TaskRetryError
		switch {
		case cancelRequested:
			op.Status = cancelStatus
		case errors.Is(err, tasks.TaskCancelledError{}):
			var cancelled tasks.TaskCancelledError
			if errors.As(err, &cancelled) && cancelled.System {
				op.Status = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
			} else {
				op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
			}
		case errors.As(err, &taskRetryError):
			op.Status = v1.OperationStatus_STATUS_PENDING
		default:
			op.Status = v1.OperationStatus_STATUS_ERROR
		}

		if op.DisplayMessage != "" {
			op.DisplayMessage = err.Error() + "\n\n" + op.DisplayMessage
		} else {
			op.DisplayMessage = err.Error()
		}

		if cancelRequested {
			if cancelStatus == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
				op.DisplayMessage += "\n\nnote: task was cancelled by system"
			} else {
				op.DisplayMessage += "\n\nnote: task was cancelled by user request"
			}
		} else if ctx.Err() != nil {
			op.DisplayMessage += "\n\nnote: task was interrupted by context cancellation or instance shutdown"
		}
	}

	op.UnixTimeEndMs = o.curTime().UnixMilli()
	if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
		op.Status = v1.OperationStatus_STATUS_SUCCESS
	}

	if o.OpLog == nil || op.Id == 0 {
		return
	}
	// Ignore ErrNotExist when a task (e.g. forgetSnapshotHelper) intentionally
	// deleted its own operation.
	if updateErr := o.OpLog.Update(op); updateErr != nil && !errors.Is(updateErr, oplog.ErrNotExist) {
		zap.S().Errorf("failed to update operation in oplog: %v", updateErr)
	}
}

// taskMetricStatus classifies a task result for metrics. Cancellations (by the
// user or by shutdown) and attempts that will be retried are not failures.
func taskMetricStatus(ctx context.Context, err error) metric.TaskStatus {
	var retryErr *tasks.TaskRetryError
	switch {
	case err == nil:
		return metric.TaskStatusSuccess
	case errors.Is(err, tasks.TaskCancelledError{}) || ctx.Err() != nil:
		return metric.TaskStatusCancelled
	case errors.As(err, &retryErr):
		return metric.TaskStatusRetrying
	default:
		return metric.TaskStatusFailed
	}
}
