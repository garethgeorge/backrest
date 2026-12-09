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

const defaultTaskLogDuration = 14 * 24 * time.Hour

// executor runs tasks. For each run it records the operation's progress and
// outcome, keeps a live log, and records metrics; running operations can be
// cancelled.
type executor struct {
	log       *oplog.OpLog
	logStore  *logstore.LogStore
	now       func() time.Time
	newRunner func(t tasks.Task, op *v1.Operation) tasks.TaskRunner

	mu sync.Mutex
	// cancels holds the cancel function of each running operation.
	cancels map[int64]context.CancelFunc
	// cancelStatus records the final status requested by cancelRunning for a
	// running operation. It distinguishes a deliberate cancellation (e.g. a user
	// pressing cancel) from the context ending because of shutdown.
	cancelStatus map[int64]v1.OperationStatus
}

func newExecutor(log *oplog.OpLog, logStore *logstore.LogStore, now func() time.Time, newRunner func(tasks.Task, *v1.Operation) tasks.TaskRunner) *executor {
	return &executor{
		log:          log,
		logStore:     logStore,
		now:          now,
		newRunner:    newRunner,
		cancels:      make(map[int64]context.CancelFunc),
		cancelStatus: make(map[int64]v1.OperationStatus),
	}
}

// run executes st. retryCount is the number of earlier attempts of this run.
func (e *executor) run(parentCtx context.Context, st tasks.ScheduledTask, retryCount int) error {
	zap.L().Info("running task", zap.String("task", st.Task.Name()), zap.String("runAt", st.RunAt.Format(time.RFC3339)))

	op := st.Op
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var logWriter io.WriteCloser
	if op != nil {
		if retryCount > 0 {
			e.prepareRetry(op, retryCount)
		}

		e.mu.Lock()
		e.cancels[op.Id] = cancel
		e.mu.Unlock()

		logID := "t-" + uuid.New().String()
		var err error
		logWriter, err = e.logStore.Create(logID, op.Id, defaultTaskLogDuration)
		if err != nil {
			zap.S().Errorf("failed to create live log writer: %v", err)
		}
		ctx = logging.ContextWithWriter(ctx, logWriter)

		op.Logref = logID
		op.UnixTimeStartMs = e.now().UnixMilli()
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
		if op.Id != 0 {
			err = e.log.Update(op)
		} else {
			err = e.log.Add(op)
		}
		if err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	} else {
		ctx = logging.ContextWithWriter(ctx, io.Discard)
	}

	defer func() {
		if op != nil {
			e.mu.Lock()
			delete(e.cancels, op.Id)
			delete(e.cancelStatus, op.Id)
			e.mu.Unlock()
		}
		if logWriter != nil {
			if err := logWriter.Close(); err != nil {
				zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
			}
		}
	}()

	start := e.now()
	runner := e.newRunner(st.Task, op)
	err := st.Task.Run(ctx, st, runner)
	if err != nil {
		runner.Logger(ctx).Error("task failed", zap.Error(err), zap.Duration("duration", e.now().Sub(start)))
	} else {
		runner.Logger(ctx).Info("task finished", zap.Duration("duration", e.now().Sub(start)))
	}
	metric.GetRegistry().RecordTaskRun(st.Task.RepoID(), st.Task.PlanID(), st.Task.Type(), e.now().Sub(start).Seconds(), taskMetricStatus(ctx, err))

	if op != nil {
		e.recordResult(ctx, op, err)
	}
	return err
}

// cancelRunning cancels the running operation opID, to be recorded with
// status. It reports false if opID is not running.
func (e *executor) cancelRunning(opID int64, status v1.OperationStatus) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	cancel, ok := e.cancels[opID]
	if ok {
		e.cancelStatus[opID] = status
		cancel()
	}
	return ok
}

// prepareRetry marks op as a retry and deletes the hook executions recorded by
// its previous attempt.
func (e *executor) prepareRetry(op *v1.Operation, retryCount int) {
	op.DisplayMessage = fmt.Sprintf("running after %d retries", retryCount)

	var prevHookOpIDs []int64
	if err := e.log.Query(oplog.Query{FlowID: &op.FlowId}, func(hookOp *v1.Operation) error {
		if h, ok := hookOp.Op.(*v1.Operation_OperationRunHook); ok && h.OperationRunHook.GetParentOp() == op.Id {
			prevHookOpIDs = append(prevHookOpIDs, hookOp.Id)
		}
		return nil
	}); err != nil {
		zap.L().Error("failed to collect previous hook execution IDs", zap.Error(err))
	}
	if len(prevHookOpIDs) > 0 {
		if err := e.log.Delete(prevHookOpIDs...); err != nil {
			zap.L().Error("failed to delete previous hook execution IDs", zap.Error(err))
		}
	}
}

// recordResult records the outcome err of op's run.
func (e *executor) recordResult(ctx context.Context, op *v1.Operation, err error) {
	if err != nil {
		e.mu.Lock()
		cancelStatus, cancelRequested := e.cancelStatus[op.Id]
		e.mu.Unlock()
		cancelRequested = cancelRequested && ctx.Err() != nil

		var retryErr *tasks.TaskRetryError
		switch {
		case errors.Is(err, tasks.TaskCancelledError{}):
			op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
		case errors.As(err, &retryErr):
			op.Status = v1.OperationStatus_STATUS_PENDING // the scheduler decides whether it retries.
		case cancelRequested:
			op.Status = cancelStatus
		default:
			op.Status = v1.OperationStatus_STATUS_ERROR
		}

		op.DisplayMessage = prependMessage(err.Error(), op.DisplayMessage)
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

	// A task (e.g. forget snapshot) may have deleted its own operation.
	if updateErr := e.log.Update(op); updateErr != nil && !errors.Is(updateErr, oplog.ErrNotExist) {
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
