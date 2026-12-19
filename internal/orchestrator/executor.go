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
	curTime    func() time.Time

	// cancelMu is a leaf lock protecting cancels and pendingCancels; it must
	// not be held while calling into the oplog, scheduler, or task callbacks.
	cancelMu       sync.Mutex
	cancels        map[int64]*runningCancel
	pendingCancels map[int64]v1.OperationStatus
}

func newTaskExecutor(
	opLog *oplog.OpLog,
	logStore *logstore.LogStore,
	instanceID func() string,
	newRunner func(tasks.Task, *v1.Operation) tasks.TaskRunner,
	curTime func() time.Time,
) *taskExecutor {
	if curTime == nil {
		curTime = time.Now
	}
	return &taskExecutor{
		opLog:          opLog,
		logStore:       logStore,
		instanceID:     instanceID,
		newRunner:      newRunner,
		curTime:        curTime,
		cancels:        make(map[int64]*runningCancel),
		pendingCancels: make(map[int64]v1.OperationStatus),
	}
}

func (e *taskExecutor) now() time.Time {
	if e.curTime != nil {
		return e.curTime()
	}
	return time.Now()
}

func (e *taskExecutor) hasOpLog() bool {
	return e.opLog != nil
}

// DeleteOps deletes operation records from the oplog.
func (e *taskExecutor) DeleteOps(ids ...int64) error {
	if e.opLog == nil || len(ids) == 0 {
		return nil
	}
	return e.opLog.Delete(ids...)
}

// CancelOp marks op with status, stamps its end time using the executor's clock,
// prepends reason (if non-nil) to DisplayMessage, and persists the update.
func (e *taskExecutor) CancelOp(op *v1.Operation, status v1.OperationStatus, reason error) error {
	if op == nil || e.opLog == nil {
		return nil
	}
	op.Status = status
	op.UnixTimeEndMs = e.now().UnixMilli()
	if reason != nil {
		if op.DisplayMessage != "" {
			op.DisplayMessage = reason.Error() + "\n\n" + op.DisplayMessage
		} else {
			op.DisplayMessage = reason.Error()
		}
	}
	return e.opLog.Update(op)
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
		if e.instanceID != nil {
			nextRun.Op.InstanceId = e.instanceID()
		}
		nextRun.Op.PlanId = t.PlanID()
		nextRun.Op.RepoId = t.Repo().GetId()
		nextRun.Op.RepoGuid = t.Repo().GetGuid()
		nextRun.Op.Status = v1.OperationStatus_STATUS_PENDING
		nextRun.Op.UnixTimeStartMs = nextRun.RunAt.UnixMilli()

		if e.opLog != nil {
			if err := e.opLog.Add(nextRun.Op); err != nil {
				return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
			}
		}
	}
	return nextRun, nil
}

// CancelRunning cancels an actively running operation's context and records
// the requested terminal status so finalizeOp can distinguish an explicit
// cancellation from instance-shutdown teardown.
func (e *taskExecutor) CancelRunning(opID int64, status v1.OperationStatus) bool {
	if opID == 0 {
		return false
	}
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

// CancelInFlight cancels an operation that has already been dequeued by the
// scheduler: if Run has registered its cancel func it cancels immediately;
// otherwise it records a pending cancel that Run observes upon registration.
func (e *taskExecutor) CancelInFlight(opID int64, status v1.OperationStatus) {
	if opID == 0 {
		return
	}
	e.cancelMu.Lock()
	defer e.cancelMu.Unlock()
	if rc, ok := e.cancels[opID]; ok {
		rc.requested = true
		rc.terminalState = status
		rc.cancel()
		return
	}
	e.pendingCancels[opID] = status
}

// TakePendingCancel removes and returns any pending cancel recorded for opID.
func (e *taskExecutor) TakePendingCancel(opID int64) (v1.OperationStatus, bool) {
	if opID == 0 {
		return v1.OperationStatus_STATUS_UNKNOWN, false
	}
	e.cancelMu.Lock()
	defer e.cancelMu.Unlock()
	status, ok := e.pendingCancels[opID]
	if ok {
		delete(e.pendingCancels, opID)
	}
	return status, ok
}

func (e *taskExecutor) cancelRequestedStatus(opID int64) (v1.OperationStatus, bool) {
	if opID == 0 {
		return v1.OperationStatus_STATUS_UNKNOWN, false
	}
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
	var registeredOpID int64
	defer func() {
		if registeredOpID != 0 {
			e.cancelMu.Lock()
			delete(e.cancels, registeredOpID)
			delete(e.pendingCancels, registeredOpID)
			e.cancelMu.Unlock()
		}
		if logWriter != nil {
			if err := logWriter.Close(); err != nil {
				zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
			}
		}
	}()

	alreadyCancelled := false
	if op != nil {
		op.UnixTimeStartMs = e.now().UnixMilli()
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}

		// Persist unpersisted operations before registering cancellation or
		// attaching live logs so both are keyed by the assigned op.Id.
		added := false
		if op.Id == 0 && e.opLog != nil {
			if err := e.opLog.Add(op); err != nil {
				zap.S().Errorf("failed to add operation to oplog: %v", err)
			} else {
				added = true
			}
		}

		if op.Id != 0 {
			registeredOpID = op.Id
			rc := &runningCancel{cancel: cancel}
			e.cancelMu.Lock()
			if pendingStatus, pending := e.pendingCancels[registeredOpID]; pending {
				delete(e.pendingCancels, registeredOpID)
				rc.requested = true
				rc.terminalState = pendingStatus
				alreadyCancelled = true
			}
			e.cancels[registeredOpID] = rc
			e.cancelMu.Unlock()
			if alreadyCancelled {
				cancel()
				cancelErr := fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, context.Canceled)
				e.finalizeOp(ctx, op, cancelErr)
				return cancelErr
			}
		}

		if e.logStore != nil {
			logID := "t-" + uuid.New().String()
			var err error
			logWriter, err = e.logStore.Create(logID, op.Id, defaultTaskLogDuration)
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

		if e.opLog != nil && op.Id != 0 && (!added || op.Logref != "") {
			if err := e.opLog.Update(op); err != nil {
				zap.S().Errorf("failed to update operation in oplog: %v", err)
			}
		}
	} else {
		ctx = logging.ContextWithWriter(ctx, io.Discard)
	}

	err := e.executeAttempt(ctx, st)
	if op != nil {
		// Suppress retry errors after an explicit cancellation so handleCompletion
		// never re-enqueues a cancelled operation.
		if err != nil && ctx.Err() != nil {
			if _, cancelRequested := e.cancelRequestedStatus(registeredOpID); cancelRequested {
				var retryErr *tasks.TaskRetryError
				if errors.As(err, &retryErr) {
					err = fmt.Errorf("%w: %v", tasks.TaskCancelledError{}, err)
				}
			}
		}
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

func (e *taskExecutor) finalizeOp(ctx context.Context, op *v1.Operation, err error) {
	if err != nil {
		cancelStatus, cancelRequested := e.cancelRequestedStatus(op.Id)
		cancelRequested = cancelRequested && ctx.Err() != nil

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

	op.UnixTimeEndMs = e.now().UnixMilli()
	if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
		op.Status = v1.OperationStatus_STATUS_SUCCESS
	}

	if e.opLog == nil {
		return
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
