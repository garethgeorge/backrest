package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/queue"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type scheduledEntry struct {
	tasks.ScheduledTask
	priority   int
	managedKey managedTaskKey // zero value indicates an unmanaged task
	runID      uint64         // unique ID assigned when a managed entry is enqueued
	retryCount int            // number of times this task has been retried
	syncGen    uint64         // scheduler syncGen when enqueued or preserved across SyncManaged
	callbacks  []func(error)
}

func (e scheduledEntry) isManaged() bool {
	return e.managedKey.taskType != ""
}

func (e scheduledEntry) Eq(other scheduledEntry) bool {
	return e.ScheduledTask.Eq(other.ScheduledTask)
}

func (e scheduledEntry) Less(other scheduledEntry) bool {
	return e.ScheduledTask.Less(other.ScheduledTask)
}

type discardedTask struct {
	entry scheduledEntry
	err   error
}

// taskScheduler owns the task queue, singleton managed repeating tasks,
// unmanaged tasks, and retry scheduling.
//
// Lock ordering: taskScheduler.mu may call onCommit / task.Next (which may
// acquire Orchestrator.mu) and executor methods (which may acquire cancelMu),
// but neither Orchestrator.mu nor cancelMu may call back into taskScheduler.
type taskScheduler struct {
	executor *taskExecutor
	curTime  func() time.Time

	mu    sync.Mutex
	queue *queue.TimePriorityQueue[scheduledEntry]
	// cfg is the config snapshot synced atomically with desiredManaged and syncGen.
	cfg *v1.Config
	// desiredManaged holds the latest config-derived spec for each managed key.
	desiredManaged map[managedTaskKey]managedTaskSpec
	// liveManaged maps each managed key with a queued, running, or retrying
	// instance to that instance's runID, preventing duplicate runs across
	// config reloads and clock-jump resets.
	liveManaged map[managedTaskKey]uint64
	// liveOps tracks non-zero operation IDs currently queued or dequeued and
	// awaiting completion so CancelOperation can bridge the dequeue-to-run window.
	liveOps   map[int64]struct{}
	nextRunID atomic.Uint64
	syncGen   uint64
	stopped   bool
}

func newTaskScheduler(
	executor *taskExecutor,
	curTime func() time.Time,
) *taskScheduler {
	if curTime == nil {
		curTime = time.Now
	}
	return &taskScheduler{
		executor:       executor,
		curTime:        curTime,
		queue:          queue.NewTimePriorityQueue[scheduledEntry](),
		desiredManaged: make(map[managedTaskKey]managedTaskSpec),
		liveManaged:    make(map[managedTaskKey]uint64),
		liveOps:        make(map[int64]struct{}),
	}
}

func (s *taskScheduler) SetStopped(stopped bool) {
	s.mu.Lock()
	s.stopped = stopped
	s.mu.Unlock()
}

// Schedule enqueues an unmanaged task for execution and returns its assigned
// operation ID (or 0 if the task produced no operation or was never scheduled).
func (s *taskScheduler) Schedule(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	s.mu.Lock()
	opID, noSchedule, err := s.enqueueLocked(t, priority, managedTaskKey{}, s.curTime(), callbacks)
	s.mu.Unlock()
	if noSchedule {
		for _, cb := range callbacks {
			go cb(nil)
		}
	}
	return opID, err
}

// enqueueLocked asks t for its next run at curTime and enqueues it. A non-zero
// key tracks the entry as a singleton managed task in liveManaged.
func (s *taskScheduler) enqueueLocked(t tasks.Task, priority int, key managedTaskKey, curTime time.Time, callbacks []func(error)) (int64, bool, error) {
	if s.stopped {
		return 0, false, fmt.Errorf("schedule task %q: %w", t.Name(), ErrOrchestratorStopped)
	}
	nextRun, err := s.executor.CreateScheduledTask(t, curTime)
	if err != nil {
		return 0, false, err
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		return 0, true, nil
	}
	entry := scheduledEntry{
		ScheduledTask: nextRun,
		priority:      priority,
		managedKey:    key,
		syncGen:       s.syncGen,
		callbacks:     callbacks,
	}
	if entry.isManaged() {
		entry.runID = s.nextRunID.Add(1)
		s.liveManaged[key] = entry.runID
	}
	if id := nextRun.Op.GetId(); id != 0 {
		s.liveOps[id] = struct{}{}
	}
	s.queue.Enqueue(nextRun.RunAt, priority, entry)
	zap.L().Info("scheduled task", zap.String("task", t.Name()), zap.String("runAt", nextRun.RunAt.Format(time.RFC3339)))
	return nextRun.Op.GetId(), false, nil
}

// SyncManaged reconciles the queue against the given config-derived repeating
// tasks and atomically commits cfg (via onCommit, if non-nil) alongside the
// scheduler's config snapshot, desiredManaged, and syncGen. Queued managed tasks
// are replaced so they reflect the latest config and clock, except queued
// retries whose target config is unchanged; currently running/dequeued managed
// tasks stay live and are rescheduled from desiredManaged when they finish.
// Queued unmanaged tasks are preserved when they remain valid for cfg.
//
// Returns applied=true when the managed queue sync executed (not skipped due to
// nil cfg, stopped scheduler, or nil oplog).
func (s *taskScheduler) SyncManaged(specs []managedTaskSpec, cfg *v1.Config, onCommit func()) (bool, error) {
	s.mu.Lock()
	if cfg == nil || s.stopped {
		s.mu.Unlock()
		return false, nil
	}

	oldCfg := s.cfg
	s.cfg = cfg
	if onCommit != nil {
		onCommit()
	}

	if !s.executor.hasOpLog() {
		s.mu.Unlock()
		return false, nil
	}

	zap.L().Info("scheduling default tasks, waiting for task queue reset.")
	s.syncGen++

	desired := make(map[managedTaskKey]managedTaskSpec, len(specs))
	for _, spec := range specs {
		desired[spec.Key] = spec
	}
	s.desiredManaged = desired

	var discarded []discardedTask
	s.queue.Filter(func(e *scheduledEntry) bool {
		if e.isManaged() {
			if e.retryCount > 0 && s.liveManaged[e.managedKey] == e.runID {
				if _, stillDesired := desired[e.managedKey]; stillDesired &&
					validateTaskForConfig(e.Task, cfg) == nil &&
					isTaskTargetUnchanged(e.Task, oldCfg, cfg) {
					e.syncGen = s.syncGen
					return true
				}
			}
			discarded = append(discarded, discardedTask{
				entry: *e,
				err:   fmt.Errorf("%w: task queue reset", tasks.TaskCancelledError{}),
			})
			return false
		}
		if err := validateTaskForConfig(e.Task, cfg); err != nil {
			discarded = append(discarded, discardedTask{
				entry: *e,
				err:   fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err),
			})
			return false
		}
		// Refresh syncGen so a preserved unmanaged task is not treated as
		// predating this sync if it completes or retries later.
		e.syncGen = s.syncGen
		return true
	})

	for _, d := range discarded {
		if id := d.entry.Op.GetId(); id != 0 {
			delete(s.liveOps, id)
		}
		if d.entry.isManaged() && s.liveManaged[d.entry.managedKey] == d.entry.runID {
			delete(s.liveManaged, d.entry.managedKey)
		}
	}
	s.cleanupDiscardedOps(discarded)

	zap.L().Info("reset task queue, scheduling new task set", zap.String("timezone", time.Now().Location().String()))

	var scheduleErr error
	now := s.curTime()
	for _, spec := range specs {
		if _, live := s.liveManaged[spec.Key]; live {
			// An instance of this managed task is already dequeued/running;
			// handleCompletion will schedule the next run from desiredManaged.
			continue
		}
		if _, _, err := s.enqueueLocked(spec.Task, spec.Priority, spec.Key, now, nil); err != nil {
			scheduleErr = multierr.Append(scheduleErr, fmt.Errorf("schedule %s: %w", spec.Task.Name(), err))
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks(discarded)
	return true, scheduleErr
}

// RescheduleManaged drops any queued instance of key and, if no instance is
// currently running, schedules its next run from the current desiredManaged spec.
func (s *taskScheduler) RescheduleManaged(key managedTaskKey) error {
	s.mu.Lock()
	if !s.executor.hasOpLog() || s.stopped {
		s.mu.Unlock()
		return nil
	}

	var discarded []discardedTask
	s.queue.Filter(func(e *scheduledEntry) bool {
		if e.isManaged() && e.managedKey == key {
			discarded = append(discarded, discardedTask{
				entry: *e,
				err:   fmt.Errorf("%w: task rescheduled", tasks.TaskCancelledError{}),
			})
			return false
		}
		return true
	})

	for _, d := range discarded {
		if id := d.entry.Op.GetId(); id != 0 {
			delete(s.liveOps, id)
		}
		if s.liveManaged[key] == d.entry.runID {
			delete(s.liveManaged, key)
		}
	}
	s.cleanupDiscardedOps(discarded)

	var scheduleErr error
	if _, live := s.liveManaged[key]; !live {
		if spec, ok := s.desiredManaged[key]; ok {
			_, _, scheduleErr = s.enqueueLocked(spec.Task, spec.Priority, spec.Key, s.curTime(), nil)
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks(discarded)
	return scheduleErr
}

// CancelOperation cancels opID if it is queued (rescheduling managed tasks
// from desiredManaged) or cancels/pends cancellation if it is in flight.
func (s *taskScheduler) CancelOperation(opID int64, status v1.OperationStatus) error {
	if opID == 0 {
		return nil
	}

	s.mu.Lock()
	entry, removed := s.queue.RemoveFunc(func(e scheduledEntry) bool {
		return e.Op != nil && e.Op.GetId() == opID
	})
	if !removed {
		_, inFlight := s.liveOps[opID]
		if inFlight {
			s.executor.CancelInFlight(opID, status)
		}
		s.mu.Unlock()
		if !inFlight {
			s.executor.CancelRunning(opID, status)
		}
		return nil
	}

	delete(s.liveOps, opID)
	if entry.isManaged() && s.liveManaged[entry.managedKey] == entry.runID {
		delete(s.liveManaged, entry.managedKey)
	}

	cancelErr := fmt.Errorf("%w: operation cancelled with status %v", tasks.TaskCancelledError{}, status)
	var opUpdateErr error
	if err := s.executor.CancelOp(entry.Op, status, nil); err != nil {
		opUpdateErr = fmt.Errorf("cancel operation: update cancelled operation: %w", err)
	}

	var rescheduleErr error
	if !s.stopped {
		if entry.isManaged() {
			if spec, ok := s.desiredManaged[entry.managedKey]; ok {
				if _, _, err := s.enqueueLocked(spec.Task, spec.Priority, spec.Key, entry.RunAt, nil); err != nil {
					rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
				}
			}
		} else if opUpdateErr == nil {
			if _, _, err := s.enqueueLocked(entry.Task, entry.priority, managedTaskKey{}, entry.RunAt, nil); err != nil {
				rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
			}
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks([]discardedTask{{entry: entry, err: cancelErr}})
	if opUpdateErr != nil {
		return multierr.Append(opUpdateErr, rescheduleErr)
	}
	return rescheduleErr
}

// RunLoop dequeues and executes tasks until ctx is cancelled.
func (s *taskScheduler) RunLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			zap.L().Info("shutting down orchestrator loop, context cancelled.")
			break
		}

		entry := s.queue.Dequeue(ctx)
		if entry.Task == nil {
			continue
		}

		// Clone the operation in case a retryable error requires resetting it.
		var originalOp *v1.Operation
		if entry.Op != nil {
			originalOp = proto.Clone(entry.Op).(*v1.Operation)
		}
		s.executor.PrepareRetryAttempt(entry.Op, entry.retryCount)

		err := s.executor.Run(ctx, entry.ScheduledTask)

		if s.handleCompletion(ctx, &entry, err, originalOp) {
			continue // Skip callbacks for retried tasks
		}

		for _, cb := range entry.callbacks {
			go cb(err)
		}
	}
}

// handleCompletion handles retry backoff or next-run rescheduling after a task
// attempt finishes. Returns true if the task was re-enqueued for retry.
func (s *taskScheduler) handleCompletion(ctx context.Context, entry *scheduledEntry, err error, originalOp *v1.Operation) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	opID := entry.Op.GetId()
	var pendingCancelStatus v1.OperationStatus
	var hadPendingCancel bool
	if opID != 0 {
		pendingCancelStatus, hadPendingCancel = s.executor.TakePendingCancel(opID)
		delete(s.liveOps, opID)
	}

	shuttingDown := s.stopped || (ctx != nil && ctx.Err() != nil)
	wasReset := entry.syncGen != s.syncGen

	var retryErr *tasks.TaskRetryError
	isRetryErr := errors.As(err, &retryErr)
	cancelUnretried := func() {
		status := v1.OperationStatus_STATUS_SYSTEM_CANCELLED
		if hadPendingCancel {
			status = pendingCancelStatus
		}
		if cancelErr := s.executor.CancelOp(entry.Op, status, nil); cancelErr != nil && !errors.Is(cancelErr, oplog.ErrNotExist) {
			zap.S().Warnf("failed to finalize unretried task %d in oplog: %v", opID, cancelErr)
		}
	}

	if entry.isManaged() && s.liveManaged[entry.managedKey] != entry.runID {
		// Superseded by a newer instance; do not mutate liveManaged or reschedule,
		// but never strand a retryable op in STATUS_PENDING.
		if isRetryErr {
			cancelUnretried()
		}
		return false
	}

	if isRetryErr {
		if !hadPendingCancel {
			canRetry := !shuttingDown
			if canRetry && wasReset {
				canRetry = s.executor.hasOpLog() && validateTaskForConfig(entry.Task, s.cfg) == nil
				if canRetry && entry.isManaged() {
					_, canRetry = s.desiredManaged[entry.managedKey]
				}
			}
			if canRetry {
				s.retryEntryLocked(entry, retryErr, originalOp)
				return true
			}
		}
		// Ensure declined/cancelled retries never remain stranded in STATUS_PENDING.
		cancelUnretried()
		if !entry.isManaged() {
			return false
		}
		// Managed task cannot retry directly (e.g. cancelled, repo renamed keeping GUID,
		// or key removed from desiredManaged); fall through to clear liveManaged
		// and reschedule from desiredManaged if still present.
	}

	if entry.isManaged() {
		delete(s.liveManaged, entry.managedKey)
		if shuttingDown {
			return false
		}
		if spec, ok := s.desiredManaged[entry.managedKey]; ok {
			if _, _, scheduleErr := s.enqueueLocked(spec.Task, spec.Priority, spec.Key, s.curTime(), nil); scheduleErr != nil && !errors.Is(scheduleErr, ErrOrchestratorStopped) {
				zap.L().Error("reschedule managed task", zap.String("key", entry.managedKey.String()), zap.Error(scheduleErr))
			}
		}
		return false
	}

	if shuttingDown || wasReset {
		return false
	}

	if _, _, e := s.enqueueLocked(entry.Task, entry.priority, managedTaskKey{}, s.curTime(), nil); e != nil && !errors.Is(e, ErrOrchestratorStopped) {
		zap.L().Error("reschedule task", zap.String("task", entry.Task.Name()), zap.Error(e))
	}
	return false
}

func (s *taskScheduler) retryEntryLocked(entry *scheduledEntry, retryErr *tasks.TaskRetryError, originalOp *v1.Operation) {
	entry.retryCount++
	delay := retryErr.Backoff(entry.retryCount)
	entry.RunAt = s.curTime().Add(delay)
	entry.Op = s.executor.ResetOpForRetry(originalOp, entry.RunAt, delay)
	if id := entry.Op.GetId(); id != 0 {
		s.liveOps[id] = struct{}{}
	}
	s.queue.Enqueue(entry.RunAt, entry.priority, *entry)

	zap.L().Info("retrying task",
		zap.String("task", entry.Task.Name()),
		zap.String("runAt", entry.RunAt.Format(time.RFC3339)),
		zap.Duration("delay", delay))
}

// Shutdown stops accepting new tasks, drains the queue, cleans up pending
// operations, and notifies discarded callbacks.
func (s *taskScheduler) Shutdown(ctx context.Context) {
	s.mu.Lock()
	s.stopped = true
	removed := s.queue.Reset()
	for _, entry := range removed {
		if id := entry.Op.GetId(); id != 0 {
			delete(s.liveOps, id)
		}
	}
	s.liveManaged = make(map[managedTaskKey]uint64)
	s.mu.Unlock()

	if len(removed) == 0 {
		return
	}

	cause := ctx.Err()
	if cause == nil {
		cause = context.Canceled
	}
	cancelErr := fmt.Errorf("%w: %w: %w", tasks.TaskCancelledError{}, ErrOrchestratorStopped, cause)
	discarded := make([]discardedTask, 0, len(removed))
	for _, entry := range removed {
		if entry.Task == nil {
			continue
		}
		discarded = append(discarded, discardedTask{
			entry: entry,
			err:   cancelErr,
		})
	}
	s.cleanupDiscardedOps(discarded)
	notifyDiscardedTasks(discarded)
}

// cleanupDiscardedOps deletes discarded managed task operations from the oplog
// and marks discarded unmanaged operations as STATUS_SYSTEM_CANCELLED.
func (s *taskScheduler) cleanupDiscardedOps(discarded []discardedTask) {
	if !s.executor.hasOpLog() || len(discarded) == 0 {
		return
	}
	var managedOpIDs []int64
	for _, d := range discarded {
		op := d.entry.Op
		if op == nil || op.GetId() == 0 {
			continue
		}
		if d.entry.isManaged() {
			managedOpIDs = append(managedOpIDs, op.GetId())
			continue
		}
		if err := s.executor.CancelOp(op, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, d.err); err != nil && !errors.Is(err, oplog.ErrNotExist) {
			zap.S().Warnf("failed to mark cancelled task %d in oplog: %v", op.GetId(), err)
		}
	}
	if len(managedOpIDs) > 0 {
		if err := s.executor.DeleteOps(managedOpIDs...); err != nil {
			zap.S().Warnf("failed to delete cancelled tasks from oplog: %v", err)
		}
	}
}

func notifyDiscardedTasks(discarded []discardedTask) {
	for _, d := range discarded {
		for _, cb := range d.entry.callbacks {
			go cb(d.err)
		}
	}
}
