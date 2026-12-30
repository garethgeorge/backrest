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
	return o.createScheduledTaskLocked(t, curTime, 0, time.Time{})
}

func (o *Orchestrator) createScheduledTaskForFollowup(t tasks.Task, curTime time.Time, followupFlowID int64) (tasks.ScheduledTask, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.createScheduledTaskLocked(t, curTime, followupFlowID, time.Time{})
}

// createScheduledTaskLocked computes t's next run and persists its pending
// operation. When followupFlowID != 0, it defaults op.FlowId and registers the
// pending op as active immediately. Caller must hold o.mu.
func (o *Orchestrator) createScheduledTaskLocked(t tasks.Task, curTime time.Time, followupFlowID int64, rescheduleAfter time.Time) (tasks.ScheduledTask, error) {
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
		if nextRun.Op.FlowId == 0 && followupFlowID != 0 {
			nextRun.Op.FlowId = followupFlowID
		}

		if o.OpLog != nil {
			if err := o.OpLog.Add(nextRun.Op); err != nil {
				return tasks.NeverScheduledTask, fmt.Errorf("add operation to oplog: %w", err)
			}
		}
		if followupFlowID != 0 && nextRun.Op.Id != 0 {
			if o.activeOps == nil {
				o.activeOps = make(map[int64]*activeOp)
			}
			o.activeOps[nextRun.Op.Id] = &activeOp{fromQueue: false}
		}
	}
	return nextRun, nil
}

type opSessionOpts struct {
	retryCount         int
	originalOp         *v1.Operation
	normalizeCancelErr bool // true for regular tasks; false for TaskTypeHook
}

// opSession encapsulates the lifecycle of one persisted Operation execution:
// OpLog persistence, activeOps cancellation registration, live log writer,
// cancellation normalization, finalization, and idempotent cleanup.
type opSession struct {
	orch               *Orchestrator
	taskName           string
	op                 *v1.Operation
	ctx                context.Context
	cancel             context.CancelFunc
	logWriter          io.WriteCloser
	logger             *zap.Logger
	registeredOpID     int64
	normalizeCancelErr bool
	closed             bool
}

func startOpSession(o *Orchestrator, parentCtx context.Context, st *tasks.ScheduledTask, opts opSessionOpts) (*opSession, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	sess := &opSession{
		orch:               o,
		taskName:           st.Task.Name(),
		op:                 st.Op,
		ctx:                ctx,
		cancel:             cancel,
		normalizeCancelErr: opts.normalizeCancelErr,
	}
	if o == nil || st.Op == nil {
		sess.logger = logging.Logger(contextWithOpLogWriter(ctx, nil), "[tasklog] ").Named(sess.taskName)
		sess.ctx = sess.WithLog(ctx)
		return sess, nil
	}

	op := st.Op
	startTimeMs := o.curTime().UnixMilli()
	added := false
	if opts.retryCount == 0 {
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
		sess.registeredOpID = op.Id
		o.mu.Lock()
		if o.activeOps == nil {
			o.activeOps = make(map[int64]*activeOp)
		}
		ao := o.activeOps[sess.registeredOpID]
		if ao == nil {
			ao = &activeOp{fromQueue: false}
			o.activeOps[sess.registeredOpID] = ao
		}
		if ao.cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
			cancelStatus := ao.cancelStatus
			if !ao.fromQueue {
				delete(o.activeOps, sess.registeredOpID)
			}
			o.mu.Unlock()
			cancel()
			cancelErr := fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, context.Canceled)
			o.finalizeOp(ctx, op, cancelErr, cancelStatus)
			return nil, cancelErr
		}
		ao.cancel = cancel
		o.mu.Unlock()
	}

	if opts.retryCount > 0 {
		op = o.prepareOperationForRetry(op, opts.originalOp, opts.retryCount)
		st.Op = op
		op.UnixTimeStartMs = startTimeMs
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
	}
	sess.op = op

	if o.logStore != nil {
		logID := "t-" + uuid.New().String()
		logWriter, err := o.logStore.Create(logID, op.Id, defaultTaskLogDuration)
		if err != nil {
			zap.S().Errorf("failed to create live log writer: %v", err)
		} else {
			sess.logWriter = logWriter
			op.Logref = logID
		}
	}

	if o.OpLog != nil && op.Id != 0 && (!added || op.Logref != "") {
		if err := o.OpLog.Update(op); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
	sess.logger = logging.Logger(contextWithOpLogWriter(ctx, sess.logWriter), "[tasklog] ").Named(sess.taskName)
	sess.ctx = sess.WithLog(ctx)
	return sess, nil
}

func (s *opSession) Ctx() context.Context { return s.ctx }
func (s *opSession) Op() *v1.Operation    { return s.op }

func (s *opSession) WithLog(baseCtx context.Context) context.Context {
	return logging.ContextWithLogger(contextWithOpLogWriter(baseCtx, s.logWriter), s.logger)
}

func (s *opSession) Logger(ctx context.Context) *zap.Logger {
	if s.logger != nil {
		return s.logger
	}
	return logging.Logger(ctx, "[tasklog] ").Named(s.taskName)
}

func (s *opSession) Finish(err error) error {
	if s == nil {
		return err
	}
	return s.FinishWithCtx(s.ctx, err)
}

func (s *opSession) FinishWithCtx(finalizeCtx context.Context, err error) error {
	if s == nil || s.closed {
		return err
	}
	defer s.Close()

	if s.orch == nil || s.op == nil {
		return err
	}
	cancelStatus := s.orch.getCancelStatus(s.registeredOpID)
	opErr := err
	if s.normalizeCancelErr {
		err = s.orch.suppressRetryOnCancel(s.ctx, err, cancelStatus)
		opErr = err
	} else if s.ctx.Err() != nil && cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
		finalizeCtx = s.ctx
		if opErr == nil {
			opErr = s.ctx.Err()
		}
	}
	s.orch.finalizeOp(finalizeCtx, s.op, opErr, cancelStatus)
	return err
}

func (s *opSession) Close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	if s.orch != nil && s.registeredOpID != 0 {
		s.orch.mu.Lock()
		if ao := s.orch.activeOps[s.registeredOpID]; ao != nil {
			ao.cancel = nil
			if !ao.fromQueue {
				delete(s.orch.activeOps, s.registeredOpID)
			}
		}
		s.orch.mu.Unlock()
	}
	if s.logWriter != nil {
		if err := s.logWriter.Close(); err != nil {
			zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
		}
	}
	if s.cancel != nil {
		s.cancel()
	}
}

func contextWithOpLogWriter(ctx context.Context, logWriter io.WriteCloser) context.Context {
	if logWriter != nil {
		return logging.ContextWithWriter(ctx, logWriter)
	}
	return logging.ContextWithWriter(ctx, io.Discard)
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

func logAndRecordTaskResult(ctx context.Context, logger *zap.Logger, t tasks.Task, start time.Time, err error) {
	if logger == nil {
		logger = zap.NewNop()
	}
	if err != nil {
		logger.Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		logger.Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(t.RepoID(), t.PlanID(), t.Type(), time.Since(start).Seconds(), taskMetricStatus(ctx, err))
}

// taskMetricStatus classifies a task result for metrics. Only explicit
// cancellation (TaskCancelledError or context.Canceled) is classified as
// cancelled; deadline expiration counts as failure.
func taskMetricStatus(ctx context.Context, err error) metric.TaskStatus {
	var retryErr *tasks.TaskRetryError
	switch {
	case err == nil:
		return metric.TaskStatusSuccess
	case errors.Is(err, tasks.TaskCancelledError{}) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)):
		return metric.TaskStatusCancelled
	case errors.As(err, &retryErr):
		return metric.TaskStatusRetrying
	default:
		return metric.TaskStatusFailed
	}
}
