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
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.createScheduledTaskLocked(t, curTime, 0, time.Time{}, nil)
}

// createScheduledTaskLocked computes t's next run and persists its pending
// operation. When followupFlowID != 0, it defaults op.FlowId. When tok != nil
// and an operation ID is assigned, tok is bound to it. Caller must hold o.mu.
func (o *Orchestrator) createScheduledTaskLocked(t tasks.Task, curTime time.Time, followupFlowID int64, rescheduleAfter time.Time, tok *cancelToken) (tasks.ScheduledTask, error) {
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
		if tok != nil && nextRun.Op.Id != 0 {
			tok.Bind(nextRun.Op.Id)
		}
	}
	return nextRun, nil
}

type opSessionConfig struct {
	TaskName    string
	TaskType    string
	RepoID      string
	PlanID      string
	Op          *v1.Operation
	ForceUpdate bool   // force timestamp refresh & OpLog.Update (e.g. retries)
	OnClose     func() // optional cleanup (e.g. hook Release + detach)
}

// persistNewOpLocked stamps an unpersisted operation as INPROGRESS and inserts
// it into OpLog. Caller must hold o.mu.
func (o *Orchestrator) persistNewOpLocked(op *v1.Operation) error {
	if o.OpLog == nil || op == nil || op.Id != 0 {
		return nil
	}
	op.UnixTimeStartMs = o.curTime().UnixMilli()
	if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
		op.Status = v1.OperationStatus_STATUS_INPROGRESS
	}
	return o.OpLog.Add(op)
}

// opSession encapsulates the lifecycle of one Operation execution: live log
// writer, logging, Prometheus metrics, OpLog updates/finalization, and
// idempotent cleanup. It never touches cancelRegistry or Orchestrator.mu.
type opSession struct {
	orch      *Orchestrator
	cfg       opSessionConfig
	op        *v1.Operation
	ctx       context.Context
	logWriter io.WriteCloser
	logger    *zap.Logger
	startedAt time.Time
	closed    bool
}

func (o *Orchestrator) startOpSession(ctx context.Context, cfg opSessionConfig) (*opSession, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	startTime := time.Now()

	// Check explicit pre-cancellation before timestamp mutation or opening a new
	// live log so prior attempt logs/hooks remain intact (and hook ops that were
	// already added under o.mu before a concurrent cancel still finalize cleanly).
	if cancelStatus := cancelStatusFromContext(ctx); cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
		l := logging.Logger(contextWithOpLogWriter(ctx, nil), "[tasklog] ").Named(cfg.TaskName)
		cancelErr := fmt.Errorf("%w: %w", newTaskCancelledError(cancelStatus), context.Canceled)
		logAndRecordOpResult(ctx, l, cfg, startTime, cancelErr, false)
		if cfg.Op != nil {
			o.finalizeOp(ctx, cfg.Op, cancelErr, cancelStatus, false)
		}
		if cfg.OnClose != nil {
			cfg.OnClose()
		}
		return nil, cancelErr
	}

	op := cfg.Op
	sess := &opSession{
		orch:      o,
		cfg:       cfg,
		op:        op,
		startedAt: startTime,
	}

	if op != nil {
		prevStatus := op.Status
		prevStart := op.UnixTimeStartMs
		if prevStatus != v1.OperationStatus_STATUS_INPROGRESS || cfg.ForceUpdate || prevStart == 0 {
			op.UnixTimeStartMs = o.curTime().UnixMilli()
		}
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_UNKNOWN {
			op.Status = v1.OperationStatus_STATUS_INPROGRESS
		}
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
		if o.OpLog != nil && op.Id != 0 &&
			(cfg.ForceUpdate || sess.logWriter != nil || op.Status != prevStatus || op.UnixTimeStartMs != prevStart) {
			if err := o.OpLog.Update(op); err != nil {
				zap.S().Errorf("failed to update operation in oplog: %v", err)
			}
		}
	}

	logCtx := contextWithOpLogWriter(ctx, sess.logWriter)
	sess.logger = logging.Logger(logCtx, "[tasklog] ").Named(cfg.TaskName)
	sess.ctx = logging.ContextWithLogger(logCtx, sess.logger)
	return sess, nil
}

func (s *opSession) Ctx() context.Context { return s.ctx }
func (s *opSession) Op() *v1.Operation    { return s.op }

// FinishTask finalizes a task operation: snapshots context error before
// reading cancel cause to avoid tearing, normalizes explicit cancellations to
// TaskCancelledError (stripping TaskRetryError), logs/records metrics, persists
// OpLog, and releases resources.
func (s *opSession) FinishTask(err error, allowRetry bool) error {
	if s == nil || s.closed {
		return err
	}
	ctx := s.ctx
	cancelStatus := v1.OperationStatus_STATUS_UNKNOWN
	if ctx.Err() == nil {
		ctx = context.WithoutCancel(ctx)
	} else {
		cancelStatus = cancelStatusFromContext(ctx)
	}
	if err != nil && cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
		err = suppressRetryOnCancel(ctx, err, cancelStatus)
	}
	s.finish(ctx, err, cancelStatus, allowRetry)
	return err
}

func (s *opSession) finish(ctx context.Context, opErr error, cancelStatus v1.OperationStatus, allowRetry bool) {
	if s == nil || s.closed {
		return
	}
	s.closed = true

	// Log BEFORE closing logWriter; record metrics even when s.op == nil or s.orch == nil.
	logAndRecordOpResult(ctx, s.logger, s.cfg, s.startedAt, opErr, allowRetry)
	if s.orch != nil && s.op != nil {
		s.orch.finalizeOp(ctx, s.op, opErr, cancelStatus, allowRetry)
	}
	s.releaseResources()
}

func (s *opSession) releaseResources() {
	if s.logWriter != nil {
		if err := s.logWriter.Close(); err != nil {
			zap.S().Warnf("failed to close log writer, logs may be partial: %v", err)
		}
		s.logWriter = nil
	}
	if s.cfg.OnClose != nil {
		s.cfg.OnClose()
		s.cfg.OnClose = nil
	}
}

func contextWithOpLogWriter(ctx context.Context, logWriter io.WriteCloser) context.Context {
	if logWriter != nil {
		return logging.ContextWithWriter(ctx, logWriter)
	}
	return logging.ContextWithWriter(ctx, io.Discard)
}

func suppressRetryOnCancel(ctx context.Context, err error, cancelStatus v1.OperationStatus) error {
	// Normalize explicit cancellations to TaskCancelledError so callers (e.g.
	// runFlow) never misclassify a cancelled child op as ScopeStatusError or
	// re-enqueue a cancelled retry.
	if err != nil && cancelStatus != v1.OperationStatus_STATUS_UNKNOWN && errors.Is(ctx.Err(), context.Canceled) {
		cancelErr := newTaskCancelledError(cancelStatus)
		var retryErr *tasks.TaskRetryError
		if errors.As(err, &retryErr) {
			return fmt.Errorf("%w: %v", cancelErr, err)
		}
		var existing tasks.TaskCancelledError
		if !errors.As(err, &existing) || (cancelErr.System && !existing.System) {
			return fmt.Errorf("%w: %w", cancelErr, err)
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
		} else if o.logStore != nil {
			for _, hookID := range prevHookExecutionIDs {
				if err := o.logStore.DeleteWithParent(hookID); err != nil {
					zap.L().Warn("failed to delete superseded logs for hook operation", zap.Int64("hook_op_id", hookID), zap.Error(err))
				}
			}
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
	if o.OpLog != nil && op.Id != 0 {
		if err := o.OpLog.Update(op); err != nil {
			zap.S().Errorf("failed to update operation in oplog: %v", err)
		}
	}
}

func prependDisplayMessage(op *v1.Operation, msg string) {
	if op.DisplayMessage != "" {
		op.DisplayMessage = msg + "\n\n" + op.DisplayMessage
	} else {
		op.DisplayMessage = msg
	}
}

// cancelOp marks op with status, stamps its end time, prepends reason (if
// non-nil) to DisplayMessage, and persists the update.
func (o *Orchestrator) cancelOp(op *v1.Operation, status v1.OperationStatus, reason error) error {
	if op == nil || op.Id == 0 || o.OpLog == nil {
		return nil
	}
	op.Status = status
	op.UnixTimeEndMs = o.curTime().UnixMilli()
	if reason != nil {
		prependDisplayMessage(op, reason.Error())
	}
	return o.OpLog.Update(op)
}

func (o *Orchestrator) finalizeOp(ctx context.Context, op *v1.Operation, err error, cancelStatus v1.OperationStatus, allowRetry bool) {
	if op == nil {
		return
	}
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
		case allowRetry && errors.As(err, &taskRetryError):
			op.Status = v1.OperationStatus_STATUS_PENDING
		default:
			op.Status = v1.OperationStatus_STATUS_ERROR
		}

		prependDisplayMessage(op, err.Error())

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

func logAndRecordOpResult(ctx context.Context, logger *zap.Logger, cfg opSessionConfig, start time.Time, err error, allowRetry bool) {
	if logger == nil {
		logger = zap.NewNop()
	}
	if err != nil {
		logger.Error("task failed", zap.Error(err), zap.Duration("duration", time.Since(start)))
	} else {
		logger.Info("task finished", zap.Duration("duration", time.Since(start)))
	}
	metric.GetRegistry().RecordTaskRun(cfg.RepoID, cfg.PlanID, cfg.TaskType, time.Since(start).Seconds(), taskMetricStatus(ctx, err, allowRetry))
}

// taskMetricStatus classifies a task result for metrics. Only explicit
// cancellation (TaskCancelledError or context.Canceled) is classified as
// cancelled; deadline expiration counts as failure.
func taskMetricStatus(ctx context.Context, err error, allowRetry bool) metric.TaskStatus {
	var retryErr *tasks.TaskRetryError
	switch {
	case err == nil:
		return metric.TaskStatusSuccess
	case errors.Is(err, tasks.TaskCancelledError{}) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)):
		return metric.TaskStatusCancelled
	case allowRetry && errors.As(err, &retryErr):
		return metric.TaskStatusRetrying
	default:
		return metric.TaskStatusFailed
	}
}
