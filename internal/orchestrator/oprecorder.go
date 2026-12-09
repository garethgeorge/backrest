package orchestrator

import (
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
)

// runRecorder records what happens to the scheduler's runs.
type runRecorder interface {
	// discarded records runs removed from the queue before running.
	discarded(runs []discardedRun)
	// cancelled records that a queued run was cancelled with status.
	cancelled(r *run, status v1.OperationStatus) error
	// retrying records that r will run again after delay, at r.RunAt.
	retrying(r *run, delay time.Duration)
	// retryAbandoned records that r asked to be retried but won't be.
	retryAbandoned(r *run, reason string)
}

// oplogRecorder records runs in their operations in the oplog.
type oplogRecorder struct {
	log *oplog.OpLog
	now func() time.Time
}

var _ runRecorder = oplogRecorder{}

// discarded deletes the operation of a job run that was never attempted, which
// is only a placeholder for an upcoming run. Any other run's operation was
// requested by someone or records an attempt that already ran, so it is kept
// and marked cancelled.
func (rec oplogRecorder) discarded(runs []discardedRun) {
	var placeholderIDs []int64
	for _, d := range runs {
		op := d.run.Op
		if op == nil || op.GetId() == 0 {
			continue
		}
		if d.run.job != nil && d.run.retryCount == 0 {
			placeholderIDs = append(placeholderIDs, op.GetId())
			continue
		}
		op.Status = v1.OperationStatus_STATUS_SYSTEM_CANCELLED
		op.UnixTimeEndMs = rec.now().UnixMilli()
		op.DisplayMessage = prependMessage(d.err.Error(), op.DisplayMessage)
		rec.update(op, "mark discarded run cancelled")
	}
	if len(placeholderIDs) > 0 {
		if err := rec.log.Delete(placeholderIDs...); err != nil {
			zap.S().Warnf("failed to delete discarded runs' operations: %v", err)
		}
	}
}

func (rec oplogRecorder) cancelled(r *run, status v1.OperationStatus) error {
	if r.Op == nil {
		return nil
	}
	r.Op.Status = status
	r.Op.UnixTimeEndMs = rec.now().UnixMilli()
	if err := rec.log.Update(r.Op); err != nil {
		return fmt.Errorf("record cancelled operation: %w", err)
	}
	return nil
}

func (rec oplogRecorder) retrying(r *run, delay time.Duration) {
	if r.Op == nil {
		return
	}
	r.Op.DisplayMessage = fmt.Sprintf("waiting for retry, current backoff delay: %v", delay)
	r.Op.UnixTimeStartMs = r.RunAt.UnixMilli()
	rec.update(r.Op, "record retry")
}

// retryAbandoned finalizes the operation of the attempt, which the executor
// left pending for the retry: it failed.
func (rec oplogRecorder) retryAbandoned(r *run, reason string) {
	op := r.Op
	if op == nil {
		return
	}
	op.Status = v1.OperationStatus_STATUS_ERROR
	if op.UnixTimeEndMs == 0 {
		op.UnixTimeEndMs = rec.now().UnixMilli()
	}
	op.DisplayMessage = prependMessage("retry abandoned: "+reason, op.DisplayMessage)
	rec.update(op, "record abandoned retry")
}

func (rec oplogRecorder) update(op *v1.Operation, what string) {
	if err := rec.log.Update(op); err != nil && !errors.Is(err, oplog.ErrNotExist) {
		zap.S().Warnf("failed to %s for operation %d: %v", what, op.GetId(), err)
	}
}

// prependMessage puts msg before an operation's existing display message.
func prependMessage(msg, existing string) string {
	if existing == "" {
		return msg
	}
	return msg + "\n\n" + existing
}
