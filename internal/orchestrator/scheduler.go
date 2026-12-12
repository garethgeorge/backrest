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
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type taskMode uint8

const (
	taskModeOneoff taskMode = iota
	taskModeManaged
)

type retryTracker struct {
	attempts   int
	originalOp *v1.Operation
}

type scheduledEntry struct {
	tasks.ScheduledTask
	priority   int
	mode       taskMode
	managedKey ManagedTaskKey
	runID      uint64
	syncGen    uint64
	retry      retryTracker
	callbacks  []func(error)
}

func (e scheduledEntry) isManaged() bool {
	return e.mode == taskModeManaged
}

func (e scheduledEntry) Eq(other scheduledEntry) bool {
	if e.runID != 0 && other.runID != 0 {
		return e.runID == other.runID
	}
	return e.ScheduledTask.Eq(other.ScheduledTask)
}

func (e scheduledEntry) Less(other scheduledEntry) bool {
	return e.ScheduledTask.Less(other.ScheduledTask)
}

type discardedEntry struct {
	entry scheduledEntry
	err   error
}

// taskScheduler owns the time-priority task queue and coordinates the lifecycle
// of one-off tasks, config-managed repeating tasks, and retryable task attempts.
type taskScheduler struct {
	mu             sync.Mutex
	queue          *queue.TimePriorityQueue[scheduledEntry]
	executor       *taskExecutor
	opLog          *oplog.OpLog
	now            func() time.Time
	stopped        bool
	nextRunID      atomic.Uint64
	syncGen        uint64
	lastConfig     *v1.Config
	desiredManaged map[ManagedTaskKey]ManagedTaskSpec
	liveManaged    map[ManagedTaskKey]uint64 // managedKey -> active runID (queued or running)
}

func newTaskScheduler(executor *taskExecutor, opLog *oplog.OpLog, now func() time.Time) *taskScheduler {
	return &taskScheduler{
		queue:          queue.NewTimePriorityQueue[scheduledEntry](),
		executor:       executor,
		opLog:          opLog,
		now:            now,
		desiredManaged: make(map[ManagedTaskKey]ManagedTaskSpec),
		liveManaged:    make(map[ManagedTaskKey]uint64),
	}
}

func (s *taskScheduler) curTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// RunLoop dequeues and executes scheduled tasks until ctx is cancelled.
func (s *taskScheduler) RunLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			zap.L().Info("shutting down orchestrator loop, context cancelled.")
			return
		}

		entry := s.queue.Dequeue(ctx)
		if entry.Task == nil {
			continue
		}

		s.executeEntry(ctx, &entry)
	}
}

// Shutdown stops new scheduling, drains the queue, cancels pending operations,
// and notifies callbacks of shutdown.
func (s *taskScheduler) Shutdown(ctx context.Context) {
	s.mu.Lock()
	s.stopped = true
	removed := s.queue.Reset()
	for _, e := range removed {
		if e.isManaged() && s.liveManaged[e.managedKey] == e.runID {
			delete(s.liveManaged, e.managedKey)
		}
	}
	s.mu.Unlock()

	if len(removed) == 0 {
		return
	}

	cause := ctx.Err()
	if cause == nil {
		cause = context.Canceled
	}
	cancelErr := fmt.Errorf("%w: %w: %w", tasks.TaskCancelledError{}, ErrOrchestratorStopped, cause)
	discarded := make([]discardedEntry, 0, len(removed))
	for _, e := range removed {
		if e.Task == nil {
			continue
		}
		discarded = append(discarded, discardedEntry{
			entry: e,
			err:   cancelErr,
		})
	}
	cleanupDiscardedOps(s.opLog, discarded)
	notifyDiscardedTasks(discarded)
}

// Schedule schedules a one-off (or caller-managed) task and returns its OpLog ID.
func (s *taskScheduler) Schedule(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return 0, fmt.Errorf("schedule task %q: %w", t.Name(), ErrOrchestratorStopped)
	}

	st, err := s.executor.CreateScheduledTask(t, s.curTime())
	if err != nil {
		s.mu.Unlock()
		return 0, err
	}
	if st.IsZero() {
		s.mu.Unlock()
		for _, cb := range callbacks {
			go cb(nil)
		}
		return 0, nil
	}

	s.enqueueEntryLocked(scheduledEntry{
		ScheduledTask: st,
		priority:      priority,
		mode:          taskModeOneoff,
		runID:         s.nextRunID.Add(1),
		syncGen:       s.syncGen,
		callbacks:     callbacks,
	})
	opID := st.Op.GetId()
	s.mu.Unlock()
	return opID, nil
}

// SyncManaged reconciles the queue against the desired config-managed task set,
// replacing queued managed tasks, preserving valid one-off tasks, and deferring
// rescheduling for any managed task that is currently executing until completion.
func (s *taskScheduler) SyncManaged(specs []ManagedTaskSpec, cfg *v1.Config) error {
	s.mu.Lock()
	if s.opLog == nil || cfg == nil || s.stopped {
		s.mu.Unlock()
		return nil
	}

	zap.L().Info("scheduling default tasks, waiting for task queue reset.")
	s.syncGen++
	s.lastConfig = cfg

	s.desiredManaged = make(map[ManagedTaskKey]ManagedTaskSpec, len(specs))
	for _, spec := range specs {
		s.desiredManaged[spec.Key] = spec
	}

	var discarded []discardedEntry
	s.queue.Filter(func(e *scheduledEntry) bool {
		if e.isManaged() {
			if s.liveManaged[e.managedKey] == e.runID {
				delete(s.liveManaged, e.managedKey)
			}
			discarded = append(discarded, discardedEntry{
				entry: *e,
				err:   fmt.Errorf("%w: task queue reset", tasks.TaskCancelledError{}),
			})
			return false
		}
		if err := ValidateTaskForConfig(e.Task, cfg); err != nil {
			discarded = append(discarded, discardedEntry{
				entry: *e,
				err:   fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err),
			})
			return false
		}
		// Refresh syncGen so a preserved one-off task (e.g. if retried later)
		// is not treated as predating this sync by completeEntry.
		e.syncGen = s.syncGen
		return true
	})

	cleanupDiscardedOps(s.opLog, discarded)

	zap.L().Info("reset task queue, scheduling new task set", zap.String("timezone", time.Now().Location().String()))

	for _, spec := range specs {
		// Any managed task still in liveManaged has already been dequeued (awaiting
		// RunAttempt or actively running). Defer scheduling its next run until
		// completeEntry finishes it so concurrent resets never duplicate active runs.
		if _, live := s.liveManaged[spec.Key]; live {
			continue
		}
		if err := s.scheduleManagedLocked(spec, s.curTime()); err != nil {
			s.mu.Unlock()
			notifyDiscardedTasks(discarded)
			return err
		}
	}

	s.mu.Unlock()
	notifyDiscardedTasks(discarded)
	return nil
}

// RescheduleManaged drops any queued instance of key and, if not currently
// executing, schedules its next run from the current desiredManaged spec.
func (s *taskScheduler) RescheduleManaged(key ManagedTaskKey) error {
	s.mu.Lock()
	if s.opLog == nil || s.stopped {
		s.mu.Unlock()
		return nil
	}

	var discarded []discardedEntry
	s.queue.Filter(func(e *scheduledEntry) bool {
		if e.isManaged() && e.managedKey == key {
			if s.liveManaged[key] == e.runID {
				delete(s.liveManaged, key)
			}
			discarded = append(discarded, discardedEntry{
				entry: *e,
				err:   fmt.Errorf("%w: plan pause updated", tasks.TaskCancelledError{}),
			})
			return false
		}
		return true
	})
	cleanupDiscardedOps(s.opLog, discarded)

	var scheduleErr error
	if _, live := s.liveManaged[key]; !live {
		if spec, ok := s.desiredManaged[key]; ok {
			scheduleErr = s.scheduleManagedLocked(spec, s.curTime())
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks(discarded)
	return scheduleErr
}

// CancelOperation cancels a queued or actively running operation.
func (s *taskScheduler) CancelOperation(opID int64, status v1.OperationStatus) error {
	s.mu.Lock()
	entry, removed := s.queue.RemoveFunc(func(e scheduledEntry) bool {
		return e.Op != nil && e.Op.GetId() == opID
	})
	if !removed {
		s.mu.Unlock()
		s.executor.CancelRunning(opID, status)
		return nil
	}

	if entry.isManaged() && s.liveManaged[entry.managedKey] == entry.runID {
		delete(s.liveManaged, entry.managedKey)
	}

	cancelErr := fmt.Errorf("%w: operation cancelled with status %v", tasks.TaskCancelledError{}, status)
	if entry.Op != nil && s.opLog != nil {
		entry.Op.Status = status
		entry.Op.UnixTimeEndMs = time.Now().UnixMilli()
		if err := s.opLog.Update(entry.Op); err != nil {
			s.mu.Unlock()
			notifyDiscardedTasks([]discardedEntry{{entry: entry, err: cancelErr}})
			return fmt.Errorf("cancel operation: update cancelled operation: %w", err)
		}
	}

	var rescheduleErr error
	if !s.stopped && entry.isManaged() {
		if spec, ok := s.desiredManaged[entry.managedKey]; ok {
			if err := s.scheduleManagedLocked(spec, entry.RunAt); err != nil {
				rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
			}
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks([]discardedEntry{{entry: entry, err: cancelErr}})
	return rescheduleErr
}

func (s *taskScheduler) executeEntry(ctx context.Context, entry *scheduledEntry) {
	if entry.Op != nil && entry.retry.originalOp == nil {
		entry.retry.originalOp = proto.Clone(entry.Op).(*v1.Operation)
	}
	if entry.retry.attempts > 0 {
		s.executor.PrepareRetryAttempt(entry.Op, entry.retry.attempts)
	}

	res, err := s.executor.RunAttempt(ctx, entry.ScheduledTask)

	var retryErr *tasks.TaskRetryError
	if !errors.As(err, &retryErr) && entry.Op != nil {
		// Persist terminal status and UnixTimeEndMs before completeEntry calls
		// NextRun(), while liveManaged still prevents concurrent SyncManaged duplicates.
		s.executor.FinalizeOp(entry.Op, res, err)
	}

	if s.completeEntry(entry, res, err, retryErr) {
		return // Retried; defer callbacks until terminal outcome.
	}

	for _, cb := range entry.callbacks {
		go cb(err)
	}
}

// completeEntry handles retry scheduling, managed task recurrence, and one-off
// continuation. Returns true if the task was requeued for retry.
func (s *taskScheduler) completeEntry(entry *scheduledEntry, res attemptResult, err error, retryErr *tasks.TaskRetryError) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if retryErr != nil {
		if s.canRetryLocked(entry, res) {
			s.requeueRetryLocked(entry, retryErr)
			return true
		}
		if entry.Op != nil {
			s.executor.FinalizeOp(entry.Op, res, err)
		}
	}

	if entry.isManaged() {
		wasLive := s.liveManaged[entry.managedKey] == entry.runID
		if wasLive {
			delete(s.liveManaged, entry.managedKey)
		}
		if !s.stopped && res.parentCtxErr == nil && wasLive {
			if spec, ok := s.desiredManaged[entry.managedKey]; ok {
				if schedErr := s.scheduleManagedLocked(spec, s.curTime()); schedErr != nil && !errors.Is(schedErr, ErrOrchestratorStopped) {
					zap.L().Error("reschedule task", zap.String("task", spec.Task.Name()), zap.Error(schedErr))
				}
			}
		}
		return false
	}

	if !s.stopped && res.ctxErr == nil && entry.syncGen == s.syncGen {
		if _, ok := entry.Task.(tasks.RecurringTask); ok {
			if _, schedErr := s.scheduleOneoffLocked(entry.Task, entry.priority, s.curTime(), nil); schedErr != nil && !errors.Is(schedErr, ErrOrchestratorStopped) {
				zap.L().Error("reschedule task", zap.String("task", entry.Task.Name()), zap.Error(schedErr))
			}
		}
	}
	return false
}

func (s *taskScheduler) canRetryLocked(entry *scheduledEntry, res attemptResult) bool {
	if s.stopped || res.ctxErr != nil {
		return false
	}
	if entry.isManaged() {
		if s.liveManaged[entry.managedKey] != entry.runID {
			return false
		}
		if _, exists := s.desiredManaged[entry.managedKey]; !exists {
			return false
		}
	}
	if entry.syncGen == s.syncGen {
		return true
	}
	return ValidateTaskForConfig(entry.Task, s.lastConfig) == nil
}

func (s *taskScheduler) requeueRetryLocked(entry *scheduledEntry, retryErr *tasks.TaskRetryError) {
	entry.retry.attempts++
	var delay time.Duration
	if retryErr.Backoff != nil {
		delay = retryErr.Backoff(entry.retry.attempts)
	}
	// TimePriorityQueue.Dequeue compares against wall-clock time.Now().
	entry.RunAt = time.Now().Add(delay)

	if entry.Op != nil {
		snapshot := entry.retry.originalOp
		if snapshot == nil {
			snapshot = entry.Op
		}
		entry.Op = s.executor.ResetOpForRetry(snapshot, entry.RunAt, delay)
	}

	s.queue.Enqueue(entry.RunAt, entry.priority, *entry)
	zap.L().Info("retrying task",
		zap.String("task", entry.Task.Name()),
		zap.String("runAt", entry.RunAt.Format(time.RFC3339)),
		zap.Duration("delay", delay))
}

func (s *taskScheduler) scheduleManagedLocked(spec ManagedTaskSpec, at time.Time) error {
	if s.stopped {
		return fmt.Errorf("schedule task %q: %w", spec.Task.Name(), ErrOrchestratorStopped)
	}
	st, err := s.executor.CreateScheduledTask(spec.Task, at)
	if err != nil {
		return fmt.Errorf("schedule %s: %w", spec.Task.Name(), err)
	}
	if st.IsZero() {
		return nil
	}

	runID := s.nextRunID.Add(1)
	s.liveManaged[spec.Key] = runID
	s.enqueueEntryLocked(scheduledEntry{
		ScheduledTask: st,
		priority:      spec.Priority,
		mode:          taskModeManaged,
		managedKey:    spec.Key,
		runID:         runID,
		syncGen:       s.syncGen,
	})
	return nil
}

func (s *taskScheduler) scheduleOneoffLocked(t tasks.Task, priority int, at time.Time, callbacks []func(error)) (int64, error) {
	if s.stopped {
		return 0, fmt.Errorf("schedule task %q: %w", t.Name(), ErrOrchestratorStopped)
	}
	st, err := s.executor.CreateScheduledTask(t, at)
	if err != nil {
		return 0, err
	}
	if st.IsZero() {
		for _, cb := range callbacks {
			go cb(nil)
		}
		return 0, nil
	}

	s.enqueueEntryLocked(scheduledEntry{
		ScheduledTask: st,
		priority:      priority,
		mode:          taskModeOneoff,
		runID:         s.nextRunID.Add(1),
		syncGen:       s.syncGen,
		callbacks:     callbacks,
	})
	return st.Op.GetId(), nil
}

func (s *taskScheduler) enqueueEntryLocked(entry scheduledEntry) {
	s.queue.Enqueue(entry.RunAt, entry.priority, entry)
	zap.L().Info("scheduled task", zap.String("task", entry.Task.Name()), zap.String("runAt", entry.RunAt.Format(time.RFC3339)))
}

// QueuedEntries returns a snapshot of all currently queued entries (intended for tests).
func (s *taskScheduler) QueuedEntries() []scheduledEntry {
	return s.queue.GetAll()
}

// ResetForTest clears queued entries and live managed tracking (intended for tests).
func (s *taskScheduler) ResetForTest() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue.Reset()
	s.liveManaged = make(map[ManagedTaskKey]uint64)
}

func notifyDiscardedTasks(discarded []discardedEntry) {
	for _, d := range discarded {
		for _, cb := range d.entry.callbacks {
			go cb(d.err)
		}
	}
}

func cleanupDiscardedOps(opLog *oplog.OpLog, discarded []discardedEntry) {
	if opLog == nil || len(discarded) == 0 {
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
		if err := opLog.Update(op); err != nil && !errors.Is(err, oplog.ErrNotExist) {
			zap.S().Warnf("failed to mark cancelled task %d in oplog: %v", op.GetId(), err)
		}
	}
	if len(managedOpIDs) > 0 {
		if err := opLog.Delete(managedOpIDs...); err != nil {
			zap.S().Warnf("failed to delete cancelled tasks from oplog: %v", err)
		}
	}
}
