package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/queue"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type scheduledEntry struct {
	tasks.ScheduledTask
	priority   int
	managedKey ManagedTaskKey // zero value indicates a one-off task
	runID      uint64         // unique ID assigned when a managed entry is enqueued
	retryCount int            // number of times this task has been retried
	syncGen    uint64         // scheduler syncGen when enqueued or preserved across SyncManaged
	callbacks  []func(error)
}

func (e scheduledEntry) isManaged() bool {
	return e.managedKey.TaskType != ""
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
// one-off tasks, and retry scheduling.
//
// Lock ordering: taskScheduler.mu may call getConfig (which acquires
// Orchestrator.mu) and executor methods (which may acquire cancelMu), but
// neither Orchestrator.mu nor cancelMu may call back into taskScheduler.
type taskScheduler struct {
	executor  *taskExecutor
	getConfig func() *v1.Config
	curTime   func() time.Time

	mu    sync.Mutex
	queue *queue.TimePriorityQueue[scheduledEntry]
	// desiredManaged holds the latest config-derived spec for each managed key.
	desiredManaged map[ManagedTaskKey]ManagedTaskSpec
	// liveManaged maps each managed key with a queued, running, or retrying
	// instance to that instance's runID, preventing duplicate runs across
	// config reloads and clock-jump resets.
	liveManaged map[ManagedTaskKey]uint64
	nextRunID   atomic.Uint64
	syncGen     uint64
	stopped     bool
}

func newTaskScheduler(
	executor *taskExecutor,
	getConfig func() *v1.Config,
	curTime func() time.Time,
) *taskScheduler {
	return &taskScheduler{
		executor:       executor,
		getConfig:      getConfig,
		curTime:        curTime,
		queue:          queue.NewTimePriorityQueue[scheduledEntry](),
		desiredManaged: make(map[ManagedTaskKey]ManagedTaskSpec),
		liveManaged:    make(map[ManagedTaskKey]uint64),
	}
}

func (s *taskScheduler) SetStopped(stopped bool) {
	s.mu.Lock()
	s.stopped = stopped
	s.mu.Unlock()
}

// Schedule enqueues a one-off task for execution and returns its assigned
// operation ID (or 0 if the task produced no operation or was never scheduled).
func (s *taskScheduler) Schedule(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	s.mu.Lock()
	opID, noSchedule, err := s.scheduleOneoffLocked(t, priority, s.curTime(), callbacks)
	s.mu.Unlock()
	if noSchedule {
		for _, cb := range callbacks {
			go cb(nil)
		}
	}
	return opID, err
}

func (s *taskScheduler) scheduleOneoffLocked(t tasks.Task, priority int, curTime time.Time, callbacks []func(error)) (int64, bool, error) {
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
		callbacks:     callbacks,
		syncGen:       s.syncGen,
	}
	s.queue.Enqueue(nextRun.RunAt, priority, entry)
	zap.L().Info("scheduled task", zap.String("task", t.Name()), zap.String("runAt", nextRun.RunAt.Format(time.RFC3339)))
	return nextRun.Op.GetId(), false, nil
}

func (s *taskScheduler) scheduleManagedLocked(spec ManagedTaskSpec, curTime time.Time) error {
	if s.stopped {
		return fmt.Errorf("schedule task %q: %w", spec.Task.Name(), ErrOrchestratorStopped)
	}
	nextRun, err := s.executor.CreateScheduledTask(spec.Task, curTime)
	if err != nil {
		return err
	}
	if nextRun.Eq(tasks.NeverScheduledTask) {
		return nil
	}
	runID := s.nextRunID.Add(1)
	entry := scheduledEntry{
		ScheduledTask: nextRun,
		priority:      spec.Priority,
		managedKey:    spec.Key,
		runID:         runID,
		syncGen:       s.syncGen,
	}
	s.queue.Enqueue(nextRun.RunAt, spec.Priority, entry)
	s.liveManaged[spec.Key] = runID
	zap.L().Info("scheduled task", zap.String("task", spec.Task.Name()), zap.String("runAt", nextRun.RunAt.Format(time.RFC3339)))
	return nil
}

// SyncManaged reconciles the queue against the given config-derived repeating
// tasks. Queued managed tasks are replaced so they reflect the latest config
// and clock; currently running/dequeued managed tasks stay live and are
// rescheduled from desiredManaged when they finish. Queued one-off tasks are
// preserved when they remain valid for cfg.
func (s *taskScheduler) SyncManaged(specs []ManagedTaskSpec, cfg *v1.Config) error {
	s.mu.Lock()
	if s.executor.opLog == nil || cfg == nil || s.stopped {
		s.mu.Unlock()
		return nil
	}

	zap.L().Info("scheduling default tasks, waiting for task queue reset.")
	s.syncGen++

	desired := make(map[ManagedTaskKey]ManagedTaskSpec, len(specs))
	for _, spec := range specs {
		desired[spec.Key] = spec
	}
	s.desiredManaged = desired

	var discarded []discardedTask
	s.queue.Filter(func(e *scheduledEntry) bool {
		if e.isManaged() {
			discarded = append(discarded, discardedTask{
				entry: *e,
				err:   fmt.Errorf("%w: task queue reset", tasks.TaskCancelledError{}),
			})
			return false
		}
		if err := ValidateTaskForConfig(e.Task, cfg); err != nil {
			discarded = append(discarded, discardedTask{
				entry: *e,
				err:   fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err),
			})
			return false
		}
		// Refresh syncGen so a preserved one-off task is not treated as
		// predating this sync if it completes or retries later.
		e.syncGen = s.syncGen
		return true
	})

	for _, d := range discarded {
		if d.entry.isManaged() && s.liveManaged[d.entry.managedKey] == d.entry.runID {
			delete(s.liveManaged, d.entry.managedKey)
		}
	}
	s.executor.CleanupDiscardedOps(discarded)

	zap.L().Info("reset task queue, scheduling new task set", zap.String("timezone", time.Now().Location().String()))

	var scheduleErr error
	now := s.curTime()
	for _, spec := range specs {
		if _, live := s.liveManaged[spec.Key]; live {
			// An instance of this managed task is already dequeued/running;
			// handleCompletion will schedule the next run from desiredManaged.
			continue
		}
		if err := s.scheduleManagedLocked(spec, now); err != nil {
			scheduleErr = fmt.Errorf("schedule %s: %w", spec.Task.Name(), err)
			break
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks(discarded)
	return scheduleErr
}

// RescheduleManaged drops any queued instance of key and, if no instance is
// currently running, schedules its next run from the current desiredManaged spec.
func (s *taskScheduler) RescheduleManaged(key ManagedTaskKey) error {
	s.mu.Lock()
	if s.executor.opLog == nil || s.stopped {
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
		if s.liveManaged[key] == d.entry.runID {
			delete(s.liveManaged, key)
		}
	}
	s.executor.CleanupDiscardedOps(discarded)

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

// CancelOperation cancels opID if it is queued (rescheduling managed tasks
// from desiredManaged) or delegates to executor.CancelRunning if in flight.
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
	if err := s.executor.MarkQueuedCancelled(entry.Op, status); err != nil {
		s.mu.Unlock()
		notifyDiscardedTasks([]discardedTask{{entry: entry, err: cancelErr}})
		return fmt.Errorf("cancel operation: update cancelled operation: %w", err)
	}

	var rescheduleErr error
	if !s.stopped {
		if entry.isManaged() {
			if spec, ok := s.desiredManaged[entry.managedKey]; ok {
				if err := s.scheduleManagedLocked(spec, entry.RunAt); err != nil {
					rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
				}
			}
		} else {
			if _, _, err := s.scheduleOneoffLocked(entry.Task, entry.priority, entry.RunAt, nil); err != nil {
				rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
			}
		}
	}
	s.mu.Unlock()

	notifyDiscardedTasks([]discardedTask{{entry: entry, err: cancelErr}})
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

		if s.handleCompletion(&entry, err, originalOp) {
			continue // Skip callbacks for retried tasks
		}

		for _, cb := range entry.callbacks {
			go cb(err)
		}
	}
}

// handleCompletion handles retry backoff or next-run rescheduling after a task
// attempt finishes. Returns true if the task was re-enqueued for retry.
func (s *taskScheduler) handleCompletion(entry *scheduledEntry, err error, originalOp *v1.Operation) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg := s.getConfig()
	stopped := s.stopped
	wasReset := entry.syncGen != s.syncGen

	if entry.isManaged() {
		if s.liveManaged[entry.managedKey] != entry.runID {
			// Superseded by a newer instance; do not mutate liveManaged or reschedule.
			return false
		}

		var retryErr *tasks.TaskRetryError
		if errors.As(err, &retryErr) && !stopped {
			canRetry := !wasReset || (s.executor.opLog != nil && ValidateTaskForConfig(entry.Task, cfg) == nil)
			if canRetry {
				s.retryEntryLocked(entry, retryErr, originalOp)
				return true
			}
			// Fall through to clear liveManaged and schedule the current
			// desiredManaged spec (e.g. if a repo was renamed keeping its GUID).
		}

		delete(s.liveManaged, entry.managedKey)
		if stopped {
			return false
		}
		if spec, ok := s.desiredManaged[entry.managedKey]; ok {
			if scheduleErr := s.scheduleManagedLocked(spec, s.curTime()); scheduleErr != nil && !errors.Is(scheduleErr, ErrOrchestratorStopped) {
				zap.L().Error("reschedule managed task", zap.String("key", entry.managedKey.String()), zap.Error(scheduleErr))
			}
		}
		return false
	}

	// One-off task completion.
	var retryErr *tasks.TaskRetryError
	if errors.As(err, &retryErr) {
		canRetry := !stopped && (!wasReset || (s.executor.opLog != nil && ValidateTaskForConfig(entry.Task, cfg) == nil))
		if canRetry {
			s.retryEntryLocked(entry, retryErr, originalOp)
			return true
		}
		return false
	}

	if stopped || wasReset {
		return false
	}

	if _, _, e := s.scheduleOneoffLocked(entry.Task, entry.priority, s.curTime(), nil); e != nil && !errors.Is(e, ErrOrchestratorStopped) {
		zap.L().Error("reschedule task", zap.String("task", entry.Task.Name()), zap.Error(e))
	}
	return false
}

func (s *taskScheduler) retryEntryLocked(entry *scheduledEntry, retryErr *tasks.TaskRetryError, originalOp *v1.Operation) {
	entry.retryCount++
	delay := retryErr.Backoff(entry.retryCount)
	entry.RunAt = s.curTime().Add(delay)
	entry.Op = s.executor.ResetOpForRetry(originalOp, entry.RunAt, delay)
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
	s.liveManaged = make(map[ManagedTaskKey]uint64)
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
	s.executor.CleanupDiscardedOps(discarded)
	notifyDiscardedTasks(discarded)
}

func notifyDiscardedTasks(discarded []discardedTask) {
	for _, d := range discarded {
		for _, cb := range d.entry.callbacks {
			go cb(d.err)
		}
	}
}
