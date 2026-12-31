package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

// flowContinuation holds flow-wide state once step 0 advances into follow-ups.
type flowContinuation struct {
	root     tasks.ScheduledTask // immutable step-0 anchor (Task + Op)
	steps    []tasks.Task        // FIFO remaining follow-up steps
	priorRes tasks.ScopeResult   // merged outcome of completed steps (no ExtraVars)
}

// jobHandle tracks the complete lifecycle of a single queued, running, or
// retrying job, unifying queue membership, managed-slot attachment, retry
// state, cancellation, and multi-step flow continuation.
type jobHandle struct {
	tasks.ScheduledTask
	priority   int
	slot       *scheduleSlot // non-nil while attached to a managed scheduleSlot
	retryCount int           // number of times the active step has been retried
	originalOp *v1.Operation // clean pre-attempt-1 snapshot used to reset Op before each retry
	callbacks  []func(error)
	cancel     *cancelToken      // shared across all task ops in this flow
	flow       *flowContinuation // nil on step 0; allocated once step 0 advances into follow-ups
}

func (j *jobHandle) root() tasks.ScheduledTask {
	if j == nil {
		return tasks.ScheduledTask{}
	}
	if j.flow != nil {
		return j.flow.root
	}
	return j.ScheduledTask
}

func (j *jobHandle) isManaged() bool {
	return j != nil && j.slot != nil
}

func (j *jobHandle) Eq(other *jobHandle) bool {
	return j == other
}

func (j *jobHandle) Less(other *jobHandle) bool {
	if j == nil || other == nil {
		return j == nil && other != nil
	}
	return j.ScheduledTask.Less(other.ScheduledTask)
}

// scheduleSlot tracks a config-derived managed task alongside its live job
// handle. When removed from config while an instance is still executing,
// spec.Task is nil (drain slot) until that job finishes.
type scheduleSlot struct {
	spec    managedTaskSpec
	current *jobHandle // non-nil iff an instance is currently queued, running, or retrying
	halted  bool       // true once a one-shot managed task finished terminally or was cancelled
}

type discardedJob struct {
	job *jobHandle
	err error
}

// supersedeScheduleLocked replaces the schedule slot at key with spec, pruning
// any queued job and cancelling any in-flight job with STATUS_SYSTEM_CANCELLED
// before immediately enqueuing spec.
// Caller must hold o.mu.
func (o *Orchestrator) supersedeScheduleLocked(key managedTaskKey, spec managedTaskSpec) error {
	o.pruneQueueLocked(func(j *jobHandle) error {
		if j.slot != nil && j.slot.spec.Key == key {
			return fmt.Errorf("%w: superseded by updated managed task", tasks.TaskCancelledError{})
		}
		return nil
	})

	if o.schedules == nil {
		o.schedules = make(map[managedTaskKey]*scheduleSlot)
	}
	slot := o.schedules[key]
	if slot == nil {
		slot = &scheduleSlot{spec: spec}
		o.schedules[key] = slot
	} else {
		if slot.current != nil {
			slot.current.cancel.Cancel(v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
			slot.current = nil
		}
		slot.spec = spec
		slot.halted = false
	}

	_, _, err := o.enqueueLocked(spec.Task, spec.Priority, slot, o.curTime(), time.Time{}, nil)
	return err
}

// ScheduleTask enqueues an unmanaged one-off task for execution and returns its
// assigned operation ID (or 0 if the task produced no operation or was never
// scheduled).
func (o *Orchestrator) ScheduleTask(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	o.mu.Lock()
	opID, noSchedule, err := o.enqueueLocked(t, priority, nil, o.curTime(), time.Time{}, callbacks)
	o.mu.Unlock()
	if noSchedule {
		for _, cb := range callbacks {
			go cb(nil)
		}
	}
	return opID, err
}

// enqueueLocked asks t for its next run at curTime (respecting rescheduleAfter
// when non-zero) and enqueues it. A non-nil slot attaches the job as that
// slot's active managed instance. Caller must hold o.mu.
func (o *Orchestrator) enqueueLocked(t tasks.Task, priority int, slot *scheduleSlot, curTime, rescheduleAfter time.Time, callbacks []func(error)) (int64, bool, error) {
	if o.stopped {
		return 0, false, fmt.Errorf("schedule task %q: %w", t.Name(), ErrOrchestratorStopped)
	}
	nextRun, err := o.createScheduledTaskLocked(t, curTime, 0, rescheduleAfter, nil)
	if err != nil {
		return 0, false, err
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		return 0, true, nil
	}
	tok := o.cancels.NewToken()
	tok.Bind(nextRun.Op.GetId())
	job := &jobHandle{
		ScheduledTask: nextRun,
		priority:      priority,
		slot:          slot,
		callbacks:     callbacks,
		cancel:        tok,
	}
	if slot != nil {
		slot.current = job
	}
	o.queue.Enqueue(nextRun.RunAt, priority, job)
	zap.L().Info("scheduled task", zap.String("task", t.Name()), zap.String("runAt", nextRun.RunAt.Format(time.RFC3339)))
	return nextRun.Op.GetId(), false, nil
}

// clearSlotCurrentLocked clears slot.current if it points to job and deletes
// any drain slot once its in-flight job has finished. Caller must hold o.mu.
func (o *Orchestrator) clearSlotCurrentLocked(job *jobHandle) {
	if job == nil || job.slot == nil {
		return
	}
	slot := job.slot
	if slot.current == job {
		slot.current = nil
		if slot.spec.Task == nil && o.schedules[slot.spec.Key] == slot {
			delete(o.schedules, slot.spec.Key)
		}
	}
}

// reconcileSchedulesLocked updates o.schedules to match specs, preserving
// existing *scheduleSlot pointers (and their live job handles) across reloads.
// Removed keys with an in-flight job become drain slots (spec.Task == nil)
// until that job finishes. Caller must hold o.mu.
func (o *Orchestrator) reconcileSchedulesLocked(specs []managedTaskSpec) {
	if o.schedules == nil {
		o.schedules = make(map[managedTaskKey]*scheduleSlot, len(specs))
	}
	seen := make(map[managedTaskKey]struct{}, len(specs))
	for _, spec := range specs {
		seen[spec.Key] = struct{}{}
		slot := o.schedules[spec.Key]
		if slot == nil {
			o.schedules[spec.Key] = &scheduleSlot{spec: spec}
			continue
		}
		if slot.spec.Task != nil && slot.spec.sameConfig(spec) {
			continue
		}
		slot.spec = spec
		slot.halted = false
	}
	for key, slot := range o.schedules {
		if _, ok := seen[key]; ok {
			continue
		}
		if slot.current == nil {
			delete(o.schedules, key)
		} else {
			slot.spec = managedTaskSpec{Key: key}
			slot.halted = false
		}
	}
}

// pruneQueueLocked removes queued jobs rejected by reject, unbinds their cancel
// tokens and slot references, and discards their oplog records and callbacks.
// Caller must hold o.mu.
func (o *Orchestrator) pruneQueueLocked(reject func(*jobHandle) error) {
	var discarded []discardedJob
	o.queue.Filter(func(jp **jobHandle) bool {
		j := *jp
		if err := reject(j); err != nil {
			discarded = append(discarded, discardedJob{job: j, err: err})
			return false
		}
		return true
	})

	for _, d := range discarded {
		if d.job != nil {
			d.job.cancel.Release()
			o.clearSlotCurrentLocked(d.job)
		}
	}
	o.discardJobsLocked(discarded)
}

func validateJobForConfig(j *jobHandle, cfg *v1.Config) error {
	if err := validateTaskForConfig(j.root().Task, cfg); err != nil {
		return err
	}
	if j.flow != nil {
		return validateTaskForConfig(j.Task, cfg)
	}
	return nil
}

// syncQueueLocked prunes invalid or superseded jobs and enqueues any desired
// schedule slots that do not currently have a live job. Caller must hold o.mu.
func (o *Orchestrator) syncQueueLocked(cfg *v1.Config, resetClock bool) error {
	zap.L().Info("scheduling default tasks, waiting for task queue reset.")

	o.pruneQueueLocked(func(j *jobHandle) error {
		if j.isManaged() {
			slot := j.slot
			if o.schedules[slot.spec.Key] == slot && !slot.halted && slot.spec.Task == j.root().Task && slot.current == j && (!resetClock || j.retryCount > 0 || j.flow != nil || slot.spec.Policy == scheduleOneShot) {
				return nil
			}
			return fmt.Errorf("%w: task queue reset", tasks.TaskCancelledError{})
		}
		if err := validateJobForConfig(j, cfg); err != nil {
			return fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err)
		}
		return nil
	})

	now := o.curTime()
	zap.L().Info("reset task queue, scheduling new task set", zap.String("timezone", now.Location().String()))

	var scheduleErr error
	for _, slot := range o.schedules {
		if slot == nil || slot.spec.Task == nil || slot.current != nil || slot.halted {
			continue
		}
		if _, _, err := o.enqueueLocked(slot.spec.Task, slot.spec.Priority, slot, now, time.Time{}, nil); err != nil {
			scheduleErr = multierr.Append(scheduleErr, fmt.Errorf("schedule %s: %w", slot.spec.Task.Name(), err))
		}
	}
	return scheduleErr
}

// rescheduleOnClockJump re-evaluates non-retrying periodic managed jobs
// against the current clock while preserving carried-forward Task instances,
// one-shot managed tasks, in-progress flows, and queued retries.
func (o *Orchestrator) rescheduleOnClockJump() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.rescheduleOnClockJumpLocked()
}

func (o *Orchestrator) rescheduleOnClockJumpLocked() error {
	if o.stopped || o.OpLog == nil || len(o.schedules) == 0 {
		return nil
	}
	return o.syncQueueLocked(o.config, true)
}

// rescheduleScheduleLocked drops any queued step-0 job for key and, if no job
// is currently running, schedules its next run from o.schedules[key].
// Caller must hold o.mu.
func (o *Orchestrator) rescheduleScheduleLocked(key managedTaskKey) error {
	if o.OpLog == nil || o.stopped {
		return nil
	}

	o.pruneQueueLocked(func(j *jobHandle) error {
		if j.slot != nil && j.slot.spec.Key == key && j.flow == nil {
			return fmt.Errorf("%w: task rescheduled", tasks.TaskCancelledError{})
		}
		return nil
	})

	if slot := o.schedules[key]; slot != nil && slot.spec.Task != nil && slot.current == nil && !slot.halted {
		_, _, err := o.enqueueLocked(slot.spec.Task, slot.spec.Priority, slot, o.curTime(), time.Time{}, nil)
		return err
	}
	return nil
}

// CancelOperation cancels opID if it is queued (rescheduling periodic managed
// tasks from o.schedules, or halting one-shot managed tasks) or cancels/marks
// it if in flight.
func (o *Orchestrator) CancelOperation(opID int64, status v1.OperationStatus) error {
	if opID == 0 {
		return nil
	}
	if status == v1.OperationStatus_STATUS_UNKNOWN {
		status = v1.OperationStatus_STATUS_USER_CANCELLED
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	job, removed := o.queue.RemoveFunc(func(j *jobHandle) bool {
		return j != nil && j.Op != nil && j.Op.GetId() == opID
	})
	if !removed {
		o.cancels.Cancel(opID, status)
		return nil
	}

	job.cancel.Release()
	o.clearSlotCurrentLocked(job)

	cancelErr := fmt.Errorf("%w: operation cancelled with status %v", tasks.TaskCancelledError{}, status)
	var opUpdateErr error
	if err := o.cancelOp(job.Op, status, nil); err != nil {
		opUpdateErr = fmt.Errorf("cancel operation: update cancelled operation: %w", err)
	}

	var rescheduleErr error
	if !o.stopped && job.isManaged() {
		slot := job.slot
		if o.schedules[slot.spec.Key] == slot && slot.spec.Task != nil && slot.current == nil {
			if slot.spec.Policy == scheduleOneShot {
				if slot.spec.Task == job.root().Task {
					slot.halted = true
				}
			} else if !slot.halted {
				// When job.flow != nil, step 0 already completed: reschedule from now
				// without shifting CLOCK_LAST_RUN_TIME by the follow-up's retry backoff.
				rescheduleAt := o.curTime()
				var rescheduleAfter time.Time
				if job.flow == nil {
					if job.RunAt.After(rescheduleAt) {
						rescheduleAt = job.RunAt
					}
					rescheduleAfter = rescheduleAt
				}
				if _, _, err := o.enqueueLocked(slot.spec.Task, slot.spec.Priority, slot, rescheduleAt, rescheduleAfter, nil); err != nil {
					rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
				}
			}
		}
	}

	for _, cb := range job.callbacks {
		go cb(cancelErr)
	}
	if opUpdateErr != nil {
		return multierr.Append(opUpdateErr, rescheduleErr)
	}
	return rescheduleErr
}

// runLoop dequeues and executes tasks until ctx is cancelled.
func (o *Orchestrator) runLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			zap.L().Info("shutting down orchestrator loop, context cancelled.")
			break
		}

		job := o.queue.Dequeue(ctx)
		if job == nil || job.Task == nil {
			continue
		}

		err := o.runJob(ctx, job, true)

		retried, finalErr := o.completeJob(ctx, job, err)
		if retried {
			continue // Skip callbacks for retried tasks
		}

		for _, cb := range job.callbacks {
			go cb(finalErr)
		}
	}
}

// handleCompletion handles retry backoff or next-run rescheduling after a task
// attempt finishes. Returns true if the task was re-enqueued for retry.
func (o *Orchestrator) handleCompletion(ctx context.Context, job *jobHandle, err error) bool {
	retried, _ := o.completeJob(ctx, job, err)
	return retried
}

// completeJob resolves a finished attempt in one place: retrying if eligible,
// finalizing declined retries as cancelled, releasing cancel tokens, and
// rescheduling periodic managed slots (or halting one-shot managed slots).
func (o *Orchestrator) completeJob(ctx context.Context, job *jobHandle, err error) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	opID := job.Op.GetId()
	pendingStatus := job.cancel.Status()
	hadPendingCancel := pendingStatus != v1.OperationStatus_STATUS_UNKNOWN
	shuttingDown := o.stopped || (ctx != nil && ctx.Err() != nil)
	superseded := job.isManaged() && job.slot.current != job
	rootTask := job.root().Task

	var retryErr *tasks.TaskRetryError
	if errors.As(err, &retryErr) {
		var canRetry bool
		if !superseded && !hadPendingCancel && !shuttingDown {
			if job.isManaged() {
				canRetry = job.slot.spec.Task == rootTask
			} else {
				canRetry = o.OpLog == nil || validateJobForConfig(job, o.config) == nil
			}
		}
		if canRetry {
			o.retryJobLocked(job, retryErr)
			return true, nil
		}
		status := v1.OperationStatus_STATUS_SYSTEM_CANCELLED
		if hadPendingCancel {
			status = pendingStatus
		}
		err = fmt.Errorf("%w: %v", newTaskCancelledError(status), err)
		if cancelErr := o.cancelOp(job.Op, status, nil); cancelErr != nil && !errors.Is(cancelErr, oplog.ErrNotExist) {
			zap.S().Warnf("failed to finalize unretried task %d in oplog: %v", opID, cancelErr)
		}
	}

	job.cancel.Release()
	if !job.isManaged() || superseded {
		return false, err
	}

	slot := job.slot
	o.clearSlotCurrentLocked(job)
	if shuttingDown || o.schedules[slot.spec.Key] != slot || slot.spec.Task == nil {
		return false, err
	}
	if slot.spec.Policy == scheduleOneShot && slot.spec.Task == rootTask {
		slot.halted = true
		return false, err
	}
	if !slot.halted {
		if _, _, scheduleErr := o.enqueueLocked(slot.spec.Task, slot.spec.Priority, slot, o.curTime(), time.Time{}, nil); scheduleErr != nil && !errors.Is(scheduleErr, ErrOrchestratorStopped) {
			zap.L().Error("reschedule managed task", zap.String("task", rootTask.Name()), zap.Error(scheduleErr))
		}
	}
	return false, err
}

func (o *Orchestrator) retryJobLocked(job *jobHandle, retryErr *tasks.TaskRetryError) {
	if job.cancel == nil {
		job.cancel = o.cancels.NewToken()
	}
	job.retryCount++
	delay := retryErr.Backoff(job.retryCount)
	job.RunAt = o.curTime().Add(delay)
	o.markOpForRetryBackoff(job.Op, retryErr, job.retryCount, job.RunAt, delay)
	job.cancel.Bind(job.Op.GetId())
	o.queue.Enqueue(job.RunAt, job.priority, job)

	zap.L().Info("retrying task",
		zap.String("task", job.Task.Name()),
		zap.String("runAt", job.RunAt.Format(time.RFC3339)),
		zap.Duration("delay", delay))
}

// shutdownQueue stops accepting new tasks, drains the queue, cleans up pending
// operations, and notifies discarded callbacks.
func (o *Orchestrator) shutdownQueue(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.stopped = true
	removed := o.queue.Reset()
	for _, job := range removed {
		if job != nil {
			job.cancel.Release()
		}
	}
	for k, slot := range o.schedules {
		slot.current = nil
		if slot.spec.Task == nil {
			delete(o.schedules, k)
		}
	}

	if len(removed) == 0 {
		return
	}

	cause := ctx.Err()
	if cause == nil {
		cause = context.Canceled
	}
	cancelErr := fmt.Errorf("%w: %w: %w", tasks.TaskCancelledError{}, ErrOrchestratorStopped, cause)
	discarded := make([]discardedJob, 0, len(removed))
	for _, job := range removed {
		if job == nil || job.Task == nil {
			continue
		}
		discarded = append(discarded, discardedJob{
			job: job,
			err: cancelErr,
		})
	}
	o.discardJobsLocked(discarded)
}

// discardJobsLocked deletes discarded managed step-0 task operations from the
// oplog, marks discarded unmanaged or follow-up operations as
// STATUS_SYSTEM_CANCELLED, and asynchronously notifies their callbacks.
func (o *Orchestrator) discardJobsLocked(discarded []discardedJob) {
	if len(discarded) == 0 {
		return
	}
	if o.OpLog != nil {
		var managedOpIDs []int64
		for _, d := range discarded {
			op := d.job.Op
			if op == nil || op.GetId() == 0 {
				continue
			}
			if d.job.isManaged() && d.job.flow == nil {
				managedOpIDs = append(managedOpIDs, op.GetId())
				continue
			}
			if err := o.cancelOp(op, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, d.err); err != nil && !errors.Is(err, oplog.ErrNotExist) {
				zap.S().Warnf("failed to mark cancelled task %d in oplog: %v", op.GetId(), err)
			}
		}
		if len(managedOpIDs) > 0 {
			if err := o.OpLog.Delete(managedOpIDs...); err != nil {
				zap.S().Warnf("failed to delete cancelled tasks from oplog: %v", err)
			}
		}
	}
	for _, d := range discarded {
		for _, cb := range d.job.callbacks {
			go cb(d.err)
		}
	}
}
