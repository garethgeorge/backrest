package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// CreateUnscheduledTask asks t for its next scheduled execution at curTime and
// persists any produced operation as STATUS_PENDING without enqueuing it.
func (o *Orchestrator) CreateUnscheduledTask(t tasks.Task, priority int, curTime time.Time) (tasks.ScheduledTask, error) {
	return o.createScheduledTask(t, curTime)
}

func (o *Orchestrator) createScheduledTask(t tasks.Task, curTime time.Time) (tasks.ScheduledTask, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.createScheduledTaskLocked(t, curTime)
}

// createScheduledTaskLocked computes t's next run and persists its pending
// operation. Caller must hold o.mu; t.Next reads o.config and o.pausedPlans
// directly via lockedTaskRunner without cloning o.config or re-acquiring o.mu.
func (o *Orchestrator) createScheduledTaskLocked(t tasks.Task, curTime time.Time) (tasks.ScheduledTask, error) {
	nextRun, err := t.Next(curTime, lockedTaskRunner{newTaskRunnerImpl(o, t, nil)})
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

		if o.OpLog != nil {
			if err := o.OpLog.Add(nextRun.Op); err != nil {
				return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
			}
		}
	}
	return nextRun, nil
}

// RunTask executes a single task attempt, managing cancellation registration,
// live log streaming, metrics, and operation status updates.
func (o *Orchestrator) RunTask(parentCtx context.Context, st tasks.ScheduledTask) error {
	return o.runTask(parentCtx, st, 0)
}

func (o *Orchestrator) runTask(parentCtx context.Context, st tasks.ScheduledTask, retryCount int) error {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	op := st.Op
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var logWriter io.WriteCloser
	var registeredOpID int64
	defer func() {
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
	}()

	if op != nil {
		op.UnixTimeStartMs = o.curTime().UnixMilli()
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}

		// Persist unpersisted operations before registering cancellation or
		// attaching live logs so both are keyed by the assigned op.Id.
		added := false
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
				o.mu.Unlock()
				cancel()
				cancelErr := fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, context.Canceled)
				o.finalizeOp(ctx, op, cancelErr, cancelStatus)
				return cancelErr
			}
			ao.cancel = cancel
			o.mu.Unlock()
		}

		o.prepareRetryAttempt(op, retryCount)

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
		if logWriter != nil {
			ctx = logging.ContextWithWriter(ctx, logWriter)
		} else {
			ctx = logging.ContextWithWriter(ctx, io.Discard)
		}

		if o.OpLog != nil && op.Id != 0 && (!added || op.Logref != "") {
			if err := o.OpLog.Update(op); err != nil {
				zap.S().Errorf("failed to update operation in oplog: %v", err)
			}
		}
	} else {
		ctx = logging.ContextWithWriter(ctx, io.Discard)
	}

	err := o.executeAttempt(ctx, st)
	if op != nil {
		var cancelStatus v1.OperationStatus
		if registeredOpID != 0 {
			o.mu.Lock()
			if ao := o.activeOps[registeredOpID]; ao != nil {
				cancelStatus = ao.cancelStatus
			}
			o.mu.Unlock()
		}
		// Suppress retry errors after an explicit cancellation so handleCompletion
		// never re-enqueues a cancelled operation.
		if err != nil && ctx.Err() != nil && cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
			var retryErr *tasks.TaskRetryError
			if errors.As(err, &retryErr) {
				err = fmt.Errorf("%w: %v", tasks.TaskCancelledError{}, err)
			}
		}
		o.finalizeOp(ctx, op, err, cancelStatus)
	}
	return err
}

func (o *Orchestrator) executeAttempt(ctx context.Context, st tasks.ScheduledTask) error {
	start := time.Now()
	runner := newTaskRunnerImpl(o, st.Task, st.Op)
	err := st.Task.Run(ctx, st, runner)

	if err != nil {
		runner.Logger(ctx).Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		runner.Logger(ctx).Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(st.Task.RepoID(), st.Task.PlanID(), st.Task.Type(), time.Since(start).Seconds(), taskMetricStatus(ctx, err))
	return err
}

// prepareRetryAttempt updates op's display message for a retry attempt and
// removes hook execution operations left behind by the previous attempt.
func (o *Orchestrator) prepareRetryAttempt(op *v1.Operation, retryCount int) {
	if op == nil || retryCount == 0 {
		return
	}
	op.DisplayMessage = fmt.Sprintf("running after %d retries", retryCount)
	if o.OpLog == nil || op.Id == 0 {
		return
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
}

// resetOpForRetry restores original op state for a retry attempt, sets its
// backoff display message and next scheduled start time, and updates the oplog.
func (o *Orchestrator) resetOpForRetry(original *v1.Operation, nextRunAt time.Time, delay time.Duration) *v1.Operation {
	if original == nil {
		return nil
	}
	original.DisplayMessage = fmt.Sprintf("waiting for retry, current backoff delay: %v", delay)
	original.UnixTimeStartMs = nextRunAt.UnixMilli()
	if o.OpLog != nil {
		if err := o.OpLog.Update(original); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
	return original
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
			op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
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
			op.DisplayMessage += "\n\nnote: task was cancelled by user request"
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
