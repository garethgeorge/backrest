package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

type runningCancel struct {
	cancel        context.CancelFunc
	requested     bool
	terminalState v1.OperationStatus
}

// taskExecutor handles single-attempt task execution: operation creation,
// live log setup, active cancellation tracking, metrics, terminal status
// recording, and retry operation cleanup/reset.
type taskExecutor struct {
	opLog      *oplog.OpLog
	logStore   *logstore.LogStore
	instanceID func() string
	newRunner  func(tasks.Task, *v1.Operation) tasks.TaskRunner

	// cancelMu is a leaf lock protecting cancels; it must not be held while
	// calling into the oplog, scheduler, or task callbacks.
	cancelMu sync.Mutex
	cancels  map[int64]*runningCancel
}

func newTaskExecutor(
	opLog *oplog.OpLog,
	logStore *logstore.LogStore,
	instanceID func() string,
	newRunner func(tasks.Task, *v1.Operation) tasks.TaskRunner,
) *taskExecutor {
	return &taskExecutor{
		opLog:      opLog,
		logStore:   logStore,
		instanceID: instanceID,
		newRunner:  newRunner,
		cancels:    make(map[int64]*runningCancel),
	}
}

// CreateScheduledTask asks t for its next scheduled execution at curTime and,
// when it produces an operation, persists it as STATUS_PENDING in the oplog.
func (e *taskExecutor) CreateScheduledTask(t tasks.Task, curTime time.Time) (tasks.ScheduledTask, error) {
	nextRun, err := t.Next(curTime, e.newRunner(t, nil))
	if err != nil {
		return tasks.NeverScheduledTask, fmt.Errorf("finding run time for task %q: %w", t.Name(), err)
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		return tasks.NeverScheduledTask, nil
	}
	nextRun.Task = t

	if nextRun.Op != nil {
		nextRun.Op.InstanceId = e.instanceID()
		nextRun.Op.PlanId = t.PlanID()
		nextRun.Op.RepoId = t.Repo().GetId()
		nextRun.Op.RepoGuid = t.Repo().GetGuid()
		nextRun.Op.Status = v1.OperationStatus_STATUS_PENDING
		nextRun.Op.UnixTimeStartMs = nextRun.RunAt.UnixMilli()

		if err := e.opLog.Add(nextRun.Op); err != nil {
			return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
		}
	}
	return nextRun, nil
}

// CancelRunning cancels an actively running operation's context and records
// the requested terminal status so finalizeOp can distinguish an explicit
// cancellation from instance-shutdown teardown.
func (e *taskExecutor) CancelRunning(opID int64, status v1.OperationStatus) bool {
	e.cancelMu.Lock()
	defer e.cancelMu.Unlock()
	rc, ok := e.cancels[opID]
	if !ok {
		return false
	}
	rc.requested = true
	rc.terminalState = status
	rc.cancel()
	return true
}

func (e *taskExecutor) cancelRequestedStatus(opID int64) (v1.OperationStatus, bool) {
	e.cancelMu.Lock()
	defer e.cancelMu.Unlock()
	rc, ok := e.cancels[opID]
	if !ok || !rc.requested {
		return v1.OperationStatus_STATUS_UNKNOWN, false
	}
	return rc.terminalState, true
}

// Run executes a single task attempt, managing cancellation registration,
// live log streaming, metrics, and operation status updates.
func (e *taskExecutor) Run(parentCtx context.Context, st tasks.ScheduledTask) error {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	op := st.Op
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var logWriter io.WriteCloser
	if op != nil {
		e.cancelMu.Lock()
		e.cancels[op.Id] = &runningCancel{cancel: cancel}
		e.cancelMu.Unlock()

		logID := "t-" + uuid.New().String()
		var err error
		logWriter, err = e.logStore.Create(logID, op.Id, defaultTaskLogDuration)
		if err != nil {
			zap.S().Errorf("failed to create live log writer: %v", err)
		}
		ctx = logging.ContextWithWriter(ctx, logWriter)

		op.Logref = logID
		op.UnixTimeStartMs = time.Now().UnixMilli()
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
		if op.Id != 0 {
			err = e.opLog.Update(op)
		} else {
			err = e.opLog.Add(op)
		}
		if err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	} else {
		ctx = logging.ContextWithWriter(ctx, io.Discard)
	}

	defer func() {
		if op != nil {
			e.cancelMu.Lock()
			delete(e.cancels, op.Id)
			e.cancelMu.Unlock()
		}
		if logWriter != nil {
			if err := logWriter.Close(); err != nil {
				zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
			}
		}
	}()

	err := e.executeAttempt(ctx, st)
	if op != nil {
		e.finalizeOp(ctx, op, err)
	}
	return err
}

func (e *taskExecutor) executeAttempt(ctx context.Context, st tasks.ScheduledTask) error {
	start := time.Now()
	runner := e.newRunner(st.Task, st.Op)
	err := st.Task.Run(ctx, st, runner)

	if err != nil {
		runner.Logger(ctx).Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		runner.Logger(ctx).Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(st.Task.RepoID(), st.Task.PlanID(), st.Task.Type(), time.Since(start).Seconds(), taskMetricStatus(ctx, err))
	return err
}

// PrepareRetryAttempt updates op's display message for a retry attempt and
// removes hook execution operations left behind by the previous attempt.
func (e *taskExecutor) PrepareRetryAttempt(op *v1.Operation, retryCount int) {
	if op == nil || retryCount == 0 {
		return
	}
	op.DisplayMessage = fmt.Sprintf("running after %d retries", retryCount)
	if e.opLog == nil {
		return
	}

	var prevHookExecutionIDs []int64
	if err := e.opLog.Query(oplog.Query{FlowID: &op.FlowId}, func(existing *v1.Operation) error {
		if hookOp, ok := existing.Op.(*v1.Operation_OperationRunHook); ok && hookOp.OperationRunHook.GetParentOp() == op.Id {
			prevHookExecutionIDs = append(prevHookExecutionIDs, existing.Id)
		}
		return nil
	}); err != nil {
		zap.L().Error("failed to collect previous hook execution IDs", zap.Error(err))
	}

	if len(prevHookExecutionIDs) > 0 {
		zap.S().Debugf("deleting previous hook execution IDs: %v", prevHookExecutionIDs)
		if err := e.opLog.Delete(prevHookExecutionIDs...); err != nil {
			zap.L().Error("failed to delete previous hook execution IDs", zap.Error(err))
		}
	}
}

// ResetOpForRetry restores original op state for a retry attempt, sets its
// backoff display message and next scheduled start time, and updates the oplog.
func (e *taskExecutor) ResetOpForRetry(original *v1.Operation, nextRunAt time.Time, delay time.Duration) *v1.Operation {
	if original == nil {
		return nil
	}
	original.DisplayMessage = fmt.Sprintf("waiting for retry, current backoff delay: %v", delay)
	original.UnixTimeStartMs = nextRunAt.UnixMilli()
	if e.opLog != nil {
		if err := e.opLog.Update(original); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
	return original
}

// MarkQueuedCancelled marks a queued operation with status and updates the oplog.
func (e *taskExecutor) MarkQueuedCancelled(op *v1.Operation, status v1.OperationStatus) error {
	if op == nil || e.opLog == nil {
		return nil
	}
	op.Status = status
	op.UnixTimeEndMs = time.Now().UnixMilli()
	return e.opLog.Update(op)
}

// CleanupDiscardedOps removes cancelled managed task operations from the oplog
// and marks cancelled one-off operations as STATUS_SYSTEM_CANCELLED.
func (e *taskExecutor) CleanupDiscardedOps(discarded []discardedTask) {
	if e.opLog == nil || len(discarded) == 0 {
		return
	}
	var managedOpIDs []int64
	nowMs := time.Now().UnixMilli()
	for _, d := range discarded {
		op := d.entry.Op
		if op == nil || op.GetId() == 0 {
			continue
		}
		if d.entry.isManaged() {
			managedOpIDs = append(managedOpIDs, op.GetId())
			continue
		}
		op.Status = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
		op.UnixTimeEndMs = nowMs
		if op.DisplayMessage != "" {
			op.DisplayMessage = d.err.Error() + "\n\n" + op.DisplayMessage
		} else {
			op.DisplayMessage = d.err.Error()
		}
		if err := e.opLog.Update(op); err != nil && !errors.Is(err, oplog.ErrNotExist) {
			zap.S().Warnf("failed to mark cancelled task %d in oplog: %v", op.GetId(), err)
		}
	}
	if len(managedOpIDs) > 0 {
		if err := e.opLog.Delete(managedOpIDs...); err != nil {
			zap.S().Warnf("failed to delete cancelled tasks from oplog: %v", err)
		}
	}
}

func (e *taskExecutor) finalizeOp(ctx context.Context, op *v1.Operation, err error) {
	if err != nil {
		cancelStatus, cancelRequested := e.cancelRequestedStatus(op.Id)
		cancelRequested = cancelRequested && ctx.Err() != nil

		var taskRetryError *tasks.TaskRetryError
		if errors.Is(err, tasks.TaskCancelledError{}) {
			op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
		} else if errors.As(err, &taskRetryError) {
			op.Status = v1.OperationStatus_STATUS_PENDING
		} else if cancelRequested {
			op.Status = cancelStatus
		} else {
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

	op.UnixTimeEndMs = time.Now().UnixMilli()
	if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
		op.Status = v1.OperationStatus_STATUS_SUCCESS
	}

	// Ignore ErrNotExist when a task (e.g. forgetSnapshotHelper) intentionally
	// deleted its own operation.
	if updateErr := e.opLog.Update(op); updateErr != nil && !errors.Is(updateErr, oplog.ErrNotExist) {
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
