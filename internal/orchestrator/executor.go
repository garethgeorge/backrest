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
	"google.golang.org/protobuf/proto"
)

const defaultTaskLogDuration = 14 * 24 * time.Hour

type runningCancel struct {
	cancel          context.CancelFunc
	cancelRequested bool
	requestedStatus v1.OperationStatus
}

type attemptResult struct {
	cancelRequested bool
	requestedStatus v1.OperationStatus
	ctxErr          error
	parentCtxErr    error
}

// taskExecutor runs single task attempts, manages live logs and running-task
// cancellation handles, records metrics, and persists operation status changes.
type taskExecutor struct {
	opLog      *oplog.OpLog
	logStore   *logstore.LogStore
	instanceID func() string
	newRunner  func(t tasks.Task, op *v1.Operation) tasks.TaskRunner

	cancelMu sync.Mutex
	cancels  map[int64]*runningCancel
}

func newTaskExecutor(
	opLog *oplog.OpLog,
	logStore *logstore.LogStore,
	instanceID func() string,
	newRunner func(t tasks.Task, op *v1.Operation) tasks.TaskRunner,
) *taskExecutor {
	return &taskExecutor{
		opLog:      opLog,
		logStore:   logStore,
		instanceID: instanceID,
		newRunner:  newRunner,
		cancels:    make(map[int64]*runningCancel),
	}
}

// CreateScheduledTask determines when t should run, builds its operation, and if
// an operation is produced, records it as STATUS_PENDING in OpLog.
func (e *taskExecutor) CreateScheduledTask(t tasks.Task, curTime time.Time) (tasks.ScheduledTask, error) {
	var runAt time.Time
	if rt, ok := t.(tasks.RecurringTask); ok {
		nextTime, err := rt.NextRun(curTime, e.newRunner(t, nil))
		if err != nil {
			return tasks.ScheduledTask{}, fmt.Errorf("finding run time for task %q: %w", t.Name(), err)
		}
		if nextTime.IsZero() {
			return tasks.ScheduledTask{}, nil
		}
		runAt = nextTime
	} else {
		runAt = curTime
		if sp, ok := t.(interface{ ScheduledAt() time.Time }); ok {
			if at := sp.ScheduledAt(); !at.IsZero() {
				runAt = at
			}
		}
	}

	nextRun := tasks.ScheduledTask{
		Task:  t,
		RunAt: runAt,
		Op:    t.NewOperation(),
	}

	if nextRun.Op != nil {
		var instID string
		if e.instanceID != nil {
			instID = e.instanceID()
		}
		nextRun.Op.InstanceId = instID
		nextRun.Op.PlanId = t.PlanID()
		nextRun.Op.RepoId = t.Repo().GetId()
		nextRun.Op.RepoGuid = t.Repo().GetGuid()
		nextRun.Op.Status = v1.OperationStatus_STATUS_PENDING
		nextRun.Op.UnixTimeStartMs = nextRun.RunAt.UnixMilli()

		if e.opLog != nil {
			if err := e.opLog.Add(nextRun.Op); err != nil {
				return tasks.ScheduledTask{}, fmt.Errorf("add operation to oplog: %w", err)
			}
		}
	}
	return nextRun, nil
}

// CancelRunning cancels an actively running task by operation ID and records the
// requested terminal status so FinalizeOp can distinguish user cancellation
// from shutdown teardown.
func (e *taskExecutor) CancelRunning(opID int64, status v1.OperationStatus) bool {
	e.cancelMu.Lock()
	defer e.cancelMu.Unlock()

	rc, ok := e.cancels[opID]
	if !ok {
		return false
	}
	rc.cancelRequested = true
	rc.requestedStatus = status
	rc.cancel()
	return true
}

// Run executes a single task attempt and immediately finalizes its operation status.
func (e *taskExecutor) Run(ctx context.Context, st tasks.ScheduledTask) error {
	res, err := e.RunAttempt(ctx, st)
	if st.Op != nil {
		e.FinalizeOp(st.Op, res, err)
	}
	return err
}

// RunAttempt runs one attempt of st, transitioning its operation to INPROGRESS
// and recording logs and metrics, without committing a terminal status so the
// caller can decide whether to retry or finalize.
func (e *taskExecutor) RunAttempt(ctx context.Context, st tasks.ScheduledTask) (attemptResult, error) {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	op := st.Op
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var logWriter io.WriteCloser
	var rc *runningCancel
	var registeredID int64

	if op != nil {
		if e.logStore != nil {
			logID := "t-" + uuid.New().String()
			var err error
			logWriter, err = e.logStore.Create(logID, op.Id, defaultTaskLogDuration)
			if err != nil {
				zap.S().Errorf("failed to create live log writer: %v", err)
			}
			op.Logref = logID
		}
		if logWriter != nil {
			runCtx = logging.ContextWithWriter(runCtx, logWriter)
		} else {
			runCtx = logging.ContextWithWriter(runCtx, io.Discard)
		}

		op.UnixTimeStartMs = time.Now().UnixMilli()
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
		if e.opLog != nil {
			var err error
			if op.Id != 0 {
				err = e.opLog.Update(op)
			} else {
				err = e.opLog.Add(op)
			}
			if err != nil {
				zap.S().Errorf("failed to update operation in oplog: %v", err)
			}
		}

		registeredID = op.Id
		rc = &runningCancel{cancel: cancel}
		e.cancelMu.Lock()
		e.cancels[registeredID] = rc
		e.cancelMu.Unlock()
	} else {
		runCtx = logging.ContextWithWriter(runCtx, io.Discard)
	}

	defer func() {
		if op != nil && rc != nil {
			e.cancelMu.Lock()
			if cur, ok := e.cancels[registeredID]; ok && cur == rc {
				delete(e.cancels, registeredID)
			}
			if op.Id != registeredID {
				if cur, ok := e.cancels[op.Id]; ok && cur == rc {
					delete(e.cancels, op.Id)
				}
			}
			e.cancelMu.Unlock()
		}
		if logWriter != nil {
			if err := logWriter.Close(); err != nil {
				zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
			}
		}
	}()

	start := time.Now()
	runner := e.newRunner(st.Task, st.Op)
	err := st.Task.Run(runCtx, st.Op, runner)

	if err != nil {
		runner.Logger(runCtx).Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		runner.Logger(runCtx).Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(st.Task.RepoID(), st.Task.PlanID(), st.Task.Type(), time.Since(start).Seconds(), taskMetricStatus(runCtx, err))

	// Capture cancellation state before defer cancel() tears down runCtx.
	res := attemptResult{
		ctxErr:       runCtx.Err(),
		parentCtxErr: ctx.Err(),
	}
	if op != nil && rc != nil {
		e.cancelMu.Lock()
		res.cancelRequested = rc.cancelRequested
		res.requestedStatus = rc.requestedStatus
		if cur, ok := e.cancels[registeredID]; ok && cur == rc {
			delete(e.cancels, registeredID)
		}
		e.cancelMu.Unlock()
	}
	return res, err
}

// FinalizeOp writes the terminal status, end timestamp, and error details for op.
func (e *taskExecutor) FinalizeOp(op *v1.Operation, res attemptResult, err error) {
	if op == nil {
		return
	}

	if err != nil {
		cancelRequested := res.cancelRequested && res.ctxErr != nil

		if errors.Is(err, tasks.TaskCancelledError{}) {
			op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
		} else if cancelRequested {
			op.Status = res.requestedStatus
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
		} else if res.ctxErr != nil {
			op.DisplayMessage += "\n\nnote: task was interrupted by context cancellation or instance shutdown"
		}
	}

	op.UnixTimeEndMs = time.Now().UnixMilli()
	if op.Status == v1.OperationStatus_STATUS_INPROGRESS {
		op.Status = v1.OperationStatus_STATUS_SUCCESS
	}

	if e.opLog != nil {
		// Ignore ErrNotExist when a task (e.g. forgetSnapshotHelper) intentionally deleted its own operation.
		if updateErr := e.opLog.Update(op); updateErr != nil && !errors.Is(updateErr, oplog.ErrNotExist) {
			zap.S().Errorf("failed to update operation in oplog: %v", updateErr)
		}
	}
}

// PrepareRetryAttempt updates op's message and cleans up child hook operations
// recorded during earlier failed attempts.
func (e *taskExecutor) PrepareRetryAttempt(op *v1.Operation, retryCount int) {
	if op == nil || retryCount == 0 {
		return
	}

	op.DisplayMessage = fmt.Sprintf("running after %d retries", retryCount)

	if e.opLog == nil {
		return
	}
	var prevHookExecutionIDs []int64
	if err := e.opLog.Query(oplog.Query{FlowID: &op.FlowId}, func(hookCandidate *v1.Operation) error {
		if hookOp, ok := hookCandidate.Op.(*v1.Operation_OperationRunHook); ok && hookOp.OperationRunHook.GetParentOp() == op.Id {
			prevHookExecutionIDs = append(prevHookExecutionIDs, hookCandidate.Id)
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

// ResetOpForRetry restores op from its pre-attempt snapshot, sets STATUS_PENDING
// with the retry backoff timestamp, and persists it in OpLog.
func (e *taskExecutor) ResetOpForRetry(originalOp *v1.Operation, runAt time.Time, delay time.Duration) *v1.Operation {
	if originalOp == nil {
		return nil
	}
	op := proto.Clone(originalOp).(*v1.Operation)
	op.Status = v1.OperationStatus_STATUS_PENDING
	op.DisplayMessage = fmt.Sprintf("waiting for retry, current backoff delay: %v", delay)
	op.UnixTimeStartMs = runAt.UnixMilli()
	op.UnixTimeEndMs = 0

	if e.opLog != nil {
		if err := e.opLog.Update(op); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
	return op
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
