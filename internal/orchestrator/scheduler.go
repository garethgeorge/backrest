package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// flowContinuation holds flow-wide state once step 0 advances into follow-ups.
// Heap-allocated so it survives TimePriorityQueue value-copies safely.
type flowContinuation struct {
	root     tasks.ScheduledTask // immutable step-0 anchor (Task + Op)
	steps    []tasks.Task        // FIFO remaining follow-up steps
	priorRes tasks.ScopeResult   // merged outcome of completed steps (no ExtraVars)
}

type scheduledEntry struct {
	tasks.ScheduledTask
	priority   int
	managedKey managedTaskKey    // zero value indicates an unmanaged task
	runID      uint64            // unique ID assigned when a managed entry is enqueued
	retryCount int               // number of times the active step has been retried
	originalOp *v1.Operation     // clean pre-attempt-1 snapshot used to reset Op before each retry
	callbacks  []func(error)
	cancel     *cancelToken      // shared across all task ops in this flow
	flow       *flowContinuation // nil on step 0; allocated once step 0 advances into follow-ups
}

func (e scheduledEntry) root() tasks.ScheduledTask {
	if e.flow != nil {
		return e.flow.root
	}
	return e.ScheduledTask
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

func (o *Orchestrator) newPendingInitializeTask(repo *v1.Repo, allowInit bool) tasks.Task {
	return tasks.NewPendingInitializeTask(
		repo,
		allowInit,
		o.initRetryInitialBackoff,
		o.initRetryMaxBackoff,
		o.onPendingRepoResolved,
	)
}

func (o *Orchestrator) onPendingRepoResolved(ctx context.Context, repoID, origURI, guid string) error {
	if o.configMgr == nil {
		return nil
	}

	var committed *v1.Repo
	var alreadyMatched bool
	var wasPending bool
	if err := o.configMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		for _, r := range c.Repos {
			if r.Id != repoID {
				continue
			}
			if (r.Guid == "" || config.IsLegacyPlaceholderGUID(r)) && r.Uri == origURI {
				wasPending = r.Guid == ""
				r.Guid = guid
				committed = proto.Clone(r).(*v1.Repo)
				c.Modno++
				return c, nil
			}
			if r.Guid == guid && r.Uri == origURI {
				alreadyMatched = true
			}
			return nil, nil
		}
		return nil, nil
	}); err != nil {
		if errors.Is(err, config.ErrConfigReadOnly) {
			return fmt.Errorf("%w: %v", tasks.TaskCancelledError{System: true}, err)
		}
		return fmt.Errorf("commit guid for repo %q: %w", repoID, err)
	}

	if committed == nil {
		if alreadyMatched {
			return nil
		}
		return fmt.Errorf("%w: pending repo %q changed or was removed during initialization", tasks.TaskCancelledError{System: true}, repoID)
	}

	zap.L().Info("reconciled repo guid", zap.String("repo", repoID))

	if err := o.RefreshConfig(); err != nil {
		zap.L().Error("orchestrator failed to refresh config after resolving pending repo", zap.String("repo", repoID), zap.Error(err))
	} else if wasPending {
		o.scheduleSnapshotIndexForRepos([]*v1.Repo{committed})
	}
	return nil
}

// SchedulePendingInitialize refreshes config from ConfigManager, cancels or
// discards any queued or in-flight InitializeTask for repo.Id, and enqueues an
// ephemeral self-retrying InitializeTask with allowInit=true.
func (o *Orchestrator) SchedulePendingInitialize(repo *v1.Repo) error {
	if repo == nil || repo.GetId() == "" {
		return errors.New("repo is required")
	}
	if repo.GetGuid() != "" {
		return fmt.Errorf("repo %q already has a guid", repo.GetId())
	}
	if repo.GetOriginInstanceId() != "" {
		return fmt.Errorf("cannot initialize remote repo %q", repo.GetId())
	}
	repo = proto.Clone(repo).(*v1.Repo)
	key := managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: repo.GetId()}

	o.mu.Lock()
	var prunedPaused bool
	if o.configMgr != nil {
		cfg, err := o.configMgr.Get()
		if err != nil {
			o.mu.Unlock()
			return fmt.Errorf("get config: %w", err)
		}
		prunedPaused, err = o.applyConfigLocked(cfg, false, key)
		if err != nil {
			o.mu.Unlock()
			if prunedPaused {
				o.OnRuntimeStateChange.Emit(struct{}{})
			}
			return err
		}
	}

	if o.stopped {
		o.mu.Unlock()
		if prunedPaused {
			o.OnRuntimeStateChange.Emit(struct{}{})
		}
		return fmt.Errorf("schedule pending initialize %q: %w", repo.GetId(), ErrOrchestratorStopped)
	}

	currentPending := findRepoByID(o.pendingRepos, repo.GetId())
	if currentPending != nil {
		repo = proto.Clone(currentPending).(*v1.Repo)
	}
	instanceID := o.config.GetInstance()

	if (o.configMgr != nil && currentPending == nil) || o.OpLog == nil {
		o.mu.Unlock()
		if prunedPaused {
			o.OnRuntimeStateChange.Emit(struct{}{})
		}
		return nil
	}

	o.pruneQueueLocked(func(e *scheduledEntry) error {
		rootTask := e.root().Task
		if isPendingInitializeTask(rootTask) && rootTask.RepoID() == repo.GetId() {
			return fmt.Errorf("%w: superseded by pending initialize task", tasks.TaskCancelledError{})
		}
		return nil
	})

	// Cancel any in-flight managed InitializeTask for repo.Id with
	// STATUS_SYSTEM_CANCELLED so it cannot retry or race with the replacement.
	m := o.managed[key]
	if m != nil && m.runID != 0 {
		m.cancel.Cancel(v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
	}

	t := o.newPendingInitializeTask(repo, true)
	if m == nil {
		m = &managedTask{
			spec: managedTaskSpec{
				Key:      key,
				Task:     t,
				Priority: tasks.TaskPriorityDefault,
				instance: instanceID,
				repo:     repo,
			},
		}
		o.managed[key] = m
	} else {
		m.spec.Key = key
		m.spec.Task = t
		m.spec.Priority = tasks.TaskPriorityDefault
		m.spec.instance = instanceID
		m.spec.repo = repo
	}

	_, _, scheduleErr := o.enqueueLocked(t, tasks.TaskPriorityDefault, key, o.curTime(), nil)
	o.mu.Unlock()

	if prunedPaused {
		o.OnRuntimeStateChange.Emit(struct{}{})
	}
	return scheduleErr
}

// ScheduleTask enqueues an unmanaged task for execution and returns its
// assigned operation ID (or 0 if the task produced no operation or was never
// scheduled).
func (o *Orchestrator) ScheduleTask(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	o.mu.Lock()
	opID, noSchedule, err := o.enqueueLocked(t, priority, managedTaskKey{}, o.curTime(), callbacks)
	o.mu.Unlock()
	if noSchedule {
		for _, cb := range callbacks {
			go cb(nil)
		}
	}
	return opID, err
}

// enqueueLocked asks t for its next run at curTime and enqueues it. A non-zero
// key tracks the entry as a singleton managed task in o.managed.
// Caller must hold o.mu.
func (o *Orchestrator) enqueueLocked(t tasks.Task, priority int, key managedTaskKey, curTime time.Time, callbacks []func(error)) (int64, bool, error) {
	return o.enqueueWithRescheduleAfterLocked(t, priority, key, curTime, time.Time{}, callbacks)
}

func (o *Orchestrator) enqueueWithRescheduleAfterLocked(t tasks.Task, priority int, key managedTaskKey, curTime, rescheduleAfter time.Time, callbacks []func(error)) (int64, bool, error) {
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
	entry := scheduledEntry{
		ScheduledTask: nextRun,
		priority:      priority,
		managedKey:    key,
		callbacks:     callbacks,
		cancel:        tok,
	}
	if entry.isManaged() {
		o.nextRunID++
		entry.runID = o.nextRunID
		if m := o.managed[key]; m != nil {
			m.runID = entry.runID
			m.cancel = tok
		}
	}
	o.queue.Enqueue(nextRun.RunAt, priority, entry)
	zap.L().Info("scheduled task", zap.String("task", t.Name()), zap.String("runAt", nextRun.RunAt.Format(time.RFC3339)))
	return nextRun.Op.GetId(), false, nil
}

// clearLiveManagedLocked clears runID/cancel on key if it matches and deletes any
// tombstone entry once its in-flight run has finished. Caller must hold o.mu.
func (o *Orchestrator) clearLiveManagedLocked(key managedTaskKey, runID uint64) {
	if m := o.managed[key]; m != nil && m.runID == runID {
		m.runID = 0
		m.cancel = nil
		if m.spec.Task == nil {
			delete(o.managed, key)
		}
	}
}

// reconcileManagedLocked replaces o.managed with specs, carrying forward
// existing Task instances whose config inputs are unchanged (including
// CollectGarbageTask and ephemeral pending InitializeTask overrides) and
// preserving live run tokens across modifications or removals (via tombstones)
// so no duplicate concurrent runs start.
// Caller must hold o.mu.
func (o *Orchestrator) reconcileManagedLocked(specs []managedTaskSpec) {
	next := make(map[managedTaskKey]*managedTask, len(specs))
	for _, spec := range specs {
		prev := o.managed[spec.Key]
		var runID uint64
		var cancel *cancelToken
		if prev != nil {
			runID = prev.runID
			cancel = prev.cancel
			if prev.spec.Task != nil && prev.spec.sameConfig(spec) {
				spec.Task = prev.spec.Task
			}
		}
		next[spec.Key] = &managedTask{spec: spec, runID: runID, cancel: cancel}
	}
	for k, prev := range o.managed {
		if _, ok := next[k]; !ok && prev.runID != 0 {
			next[k] = &managedTask{runID: prev.runID, cancel: prev.cancel}
		}
	}
	o.managed = next
}

// pruneQueueLocked removes entries rejected by reject, unbinds their cancel
// tokens and managed live tokens, and discards their oplog records and callbacks.
// Caller must hold o.mu.
func (o *Orchestrator) pruneQueueLocked(reject func(*scheduledEntry) error) {
	var discarded []discardedTask
	o.queue.Filter(func(e *scheduledEntry) bool {
		if err := reject(e); err != nil {
			discarded = append(discarded, discardedTask{entry: *e, err: err})
			return false
		}
		return true
	})

	for _, d := range discarded {
		d.entry.cancel.Unbind(d.entry.Op.GetId())
		if d.entry.isManaged() {
			o.clearLiveManagedLocked(d.entry.managedKey, d.entry.runID)
		}
	}
	o.discardEntriesLocked(discarded)
}

func validateEntryForConfig(e *scheduledEntry, cfg *v1.Config, pendingRepos []*v1.Repo) error {
	if err := validateTaskForConfig(e.root().Task, cfg, pendingRepos); err != nil {
		return err
	}
	if e.flow != nil {
		return validateTaskForConfig(e.Task, cfg, pendingRepos)
	}
	return nil
}

// syncQueueLocked prunes invalid or superseded entries and enqueues any
// desired managed tasks that are not currently live. Caller must hold o.mu.
func (o *Orchestrator) syncQueueLocked(cfg *v1.Config, pendingRepos []*v1.Repo, resetClock bool, skipEnqueueKey managedTaskKey) error {
	zap.L().Info("scheduling default tasks, waiting for task queue reset.")

	o.pruneQueueLocked(func(e *scheduledEntry) error {
		if e.isManaged() {
			m := o.managed[e.managedKey]
			if m != nil && m.spec.Task == e.root().Task && m.runID == e.runID && (!resetClock || e.retryCount > 0 || e.flow != nil || e.root().Task.Type() == tasks.TaskTypeInitialize) {
				return nil
			}
			return fmt.Errorf("%w: task queue reset", tasks.TaskCancelledError{})
		}
		if err := validateEntryForConfig(e, cfg, pendingRepos); err != nil {
			return fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err)
		}
		return nil
	})

	now := o.curTime()
	zap.L().Info("reset task queue, scheduling new task set", zap.String("timezone", now.Location().String()))

	var scheduleErr error
	for k, m := range o.managed {
		if skipEnqueueKey.taskType != "" && k == skipEnqueueKey {
			continue
		}
		if m == nil || m.spec.Task == nil || m.runID != 0 {
			continue
		}
		if _, _, err := o.enqueueLocked(m.spec.Task, m.spec.Priority, k, now, nil); err != nil {
			scheduleErr = multierr.Append(scheduleErr, fmt.Errorf("schedule %s: %w", m.spec.Task.Name(), err))
		}
	}
	return scheduleErr
}

// rescheduleOnClockJump re-evaluates non-retrying managed entries against the
// current clock while preserving carried-forward Task instances, pending
// initialize tasks, and queued retries.
func (o *Orchestrator) rescheduleOnClockJump() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.rescheduleOnClockJumpLocked()
}

func (o *Orchestrator) rescheduleOnClockJumpLocked() error {
	if o.stopped || o.OpLog == nil || len(o.managed) == 0 {
		return nil
	}
	return o.syncQueueLocked(o.config, o.pendingRepos, true, managedTaskKey{})
}

// rescheduleManagedLocked drops any queued instance of key and, if no instance
// is currently running, schedules its next run from o.managed[key].
// Caller must hold o.mu.
func (o *Orchestrator) rescheduleManagedLocked(key managedTaskKey) error {
	if o.OpLog == nil || o.stopped {
		return nil
	}

	o.pruneQueueLocked(func(e *scheduledEntry) error {
		if e.isManaged() && e.managedKey == key && e.flow == nil {
			return fmt.Errorf("%w: task rescheduled", tasks.TaskCancelledError{})
		}
		return nil
	})

	if m := o.managed[key]; m != nil && m.spec.Task != nil && m.runID == 0 {
		_, _, err := o.enqueueLocked(m.spec.Task, m.spec.Priority, key, o.curTime(), nil)
		return err
	}
	return nil
}

// CancelOperation cancels opID if it is queued (rescheduling managed tasks
// from o.managed) or cancels/marks it if in flight.
func (o *Orchestrator) CancelOperation(opID int64, status v1.OperationStatus) error {
	if opID == 0 {
		return nil
	}
	if status == v1.OperationStatus_STATUS_UNKNOWN {
		status = v1.OperationStatus_STATUS_USER_CANCELLED
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	entry, removed := o.queue.RemoveFunc(func(e scheduledEntry) bool {
		return e.Op != nil && e.Op.GetId() == opID
	})
	if !removed {
		o.cancels.Cancel(opID, status)
		return nil
	}

	entry.cancel.Unbind(opID)
	if entry.isManaged() {
		o.clearLiveManagedLocked(entry.managedKey, entry.runID)
	}

	cancelErr := fmt.Errorf("%w: operation cancelled with status %v", tasks.TaskCancelledError{}, status)
	var opUpdateErr error
	if err := o.cancelOp(entry.Op, status, nil); err != nil {
		opUpdateErr = fmt.Errorf("cancel operation: update cancelled operation: %w", err)
	}

	var rescheduleErr error
	if !o.stopped {
		// When entry.flow != nil, step 0 already completed: reschedule from now
		// without shifting CLOCK_LAST_RUN_TIME by the follow-up's retry backoff.
		rescheduleAt := o.curTime()
		var rescheduleAfter time.Time
		if entry.flow == nil {
			if entry.RunAt.After(rescheduleAt) {
				rescheduleAt = entry.RunAt
			}
			rescheduleAfter = rescheduleAt
		}
		if entry.isManaged() {
			if m := o.managed[entry.managedKey]; m != nil && m.spec.Task != nil && m.runID == 0 {
				if _, _, err := o.enqueueWithRescheduleAfterLocked(m.spec.Task, m.spec.Priority, entry.managedKey, rescheduleAt, rescheduleAfter, nil); err != nil {
					rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
				}
			}
		} else if opUpdateErr == nil {
			if _, _, err := o.enqueueWithRescheduleAfterLocked(entry.root().Task, entry.priority, managedTaskKey{}, rescheduleAt, rescheduleAfter, nil); err != nil {
				rescheduleErr = fmt.Errorf("reschedule cancelled task: %w", err)
			}
		}
	}

	for _, cb := range entry.callbacks {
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

		entry := o.queue.Dequeue(ctx)
		if entry.Task == nil {
			continue
		}

		err := o.runEntry(ctx, &entry, true)

		if o.handleCompletion(ctx, &entry, err) {
			continue // Skip callbacks for retried tasks
		}

		var retryErr *tasks.TaskRetryError
		if errors.As(err, &retryErr) {
			err = fmt.Errorf("%w: %v", tasks.TaskCancelledError{}, err)
		}

		for _, cb := range entry.callbacks {
			go cb(err)
		}
	}
}

// handleCompletion handles retry backoff or next-run rescheduling after a task
// attempt finishes. Returns true if the task was re-enqueued for retry.
func (o *Orchestrator) handleCompletion(ctx context.Context, entry *scheduledEntry, err error) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	opID := entry.Op.GetId()
	pendingStatus := entry.cancel.Status()
	hadPendingCancel := pendingStatus != v1.OperationStatus_STATUS_UNKNOWN
	shuttingDown := o.stopped || (ctx != nil && ctx.Err() != nil)
	cfg := o.config
	pendingRepos := o.pendingRepos
	rootTask := entry.root().Task

	var retryErr *tasks.TaskRetryError
	isRetryErr := errors.As(err, &retryErr)
	cancelUnretried := func() {
		status := v1.OperationStatus_STATUS_SYSTEM_CANCELLED
		if hadPendingCancel {
			status = pendingStatus
		}
		if cancelErr := o.cancelOp(entry.Op, status, nil); cancelErr != nil && !errors.Is(cancelErr, oplog.ErrNotExist) {
			zap.S().Warnf("failed to finalize unretried task %d in oplog: %v", opID, cancelErr)
		}
	}

	if entry.isManaged() {
		m := o.managed[entry.managedKey]
		if m == nil || m.runID != entry.runID {
			entry.cancel.Unbind(opID)
			// Superseded by a newer instance; do not mutate runID or reschedule,
			// but never strand a retryable op in STATUS_PENDING.
			if isRetryErr {
				cancelUnretried()
			}
			return false
		}
		if isRetryErr {
			if !hadPendingCancel && !shuttingDown && m.spec.Task == rootTask {
				o.retryEntryLocked(entry, retryErr)
				return true
			}
			cancelUnretried()
		}
		entry.cancel.Unbind(opID)
		o.clearLiveManagedLocked(entry.managedKey, entry.runID)
		if shuttingDown {
			return false
		}
		if cur := o.managed[entry.managedKey]; cur != nil && cur.spec.Task != nil {
			if _, _, scheduleErr := o.enqueueLocked(cur.spec.Task, cur.spec.Priority, entry.managedKey, o.curTime(), nil); scheduleErr != nil && !errors.Is(scheduleErr, ErrOrchestratorStopped) {
				zap.L().Error("reschedule managed task", zap.String("task", rootTask.Name()), zap.Error(scheduleErr))
			}
		}
		return false
	}

	valid := o.OpLog == nil || validateEntryForConfig(entry, cfg, pendingRepos) == nil
	if isRetryErr {
		if !hadPendingCancel && !shuttingDown && valid {
			o.retryEntryLocked(entry, retryErr)
			return true
		}
		entry.cancel.Unbind(opID)
		cancelUnretried()
		return false
	}

	entry.cancel.Unbind(opID)
	if shuttingDown || !valid {
		return false
	}
	if _, _, e := o.enqueueLocked(rootTask, entry.priority, managedTaskKey{}, o.curTime(), nil); e != nil && !errors.Is(e, ErrOrchestratorStopped) {
		zap.L().Error("reschedule task", zap.String("task", rootTask.Name()), zap.Error(e))
	}
	return false
}

func (o *Orchestrator) retryEntryLocked(entry *scheduledEntry, retryErr *tasks.TaskRetryError) {
	if entry.cancel == nil {
		entry.cancel = o.cancels.NewToken()
	}
	entry.retryCount++
	delay := retryErr.Backoff(entry.retryCount)
	entry.RunAt = o.curTime().Add(delay)
	o.markOpForRetryBackoff(entry.Op, retryErr, entry.retryCount, entry.RunAt, delay)
	entry.cancel.Bind(entry.Op.GetId())
	if entry.isManaged() {
		if m := o.managed[entry.managedKey]; m != nil && m.runID == entry.runID {
			m.cancel = entry.cancel
		}
	}
	o.queue.Enqueue(entry.RunAt, entry.priority, *entry)

	zap.L().Info("retrying task",
		zap.String("task", entry.Task.Name()),
		zap.String("runAt", entry.RunAt.Format(time.RFC3339)),
		zap.Duration("delay", delay))
}

// shutdownQueue stops accepting new tasks, drains the queue, cleans up pending
// operations, and notifies discarded callbacks.
func (o *Orchestrator) shutdownQueue(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.stopped = true
	removed := o.queue.Reset()
	for _, entry := range removed {
		entry.cancel.Unbind(entry.Op.GetId())
	}
	for k, m := range o.managed {
		m.runID = 0
		m.cancel = nil
		if m.spec.Task == nil {
			delete(o.managed, k)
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
	o.discardEntriesLocked(discarded)
}

// discardEntriesLocked deletes discarded managed task operations from the oplog,
// marks discarded unmanaged operations as STATUS_SYSTEM_CANCELLED, and
// asynchronously notifies their callbacks.
func (o *Orchestrator) discardEntriesLocked(discarded []discardedTask) {
	if len(discarded) == 0 {
		return
	}
	if o.OpLog != nil {
		var managedOpIDs []int64
		for _, d := range discarded {
			op := d.entry.Op
			if op == nil || op.GetId() == 0 {
				continue
			}
			if d.entry.isManaged() && d.entry.flow == nil {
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
		for _, cb := range d.entry.callbacks {
			go cb(d.err)
		}
	}
}
