package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
)

func isIgnoredForSchedule(op *v1.Operation) bool {
	return op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED
}

// findLastCompletedOpTime scans oplog in reverse order for the most recent
// non-pending, non-system-cancelled operation with non-zero UnixTimeEndMs matching match.
func findLastCompletedOpTime(runner TaskRunner, query oplog.Query, match func(*v1.Operation) bool) (time.Time, error) {
	var lastRan time.Time
	err := runner.QueryOperations(query.SetReversed(true), func(op *v1.Operation) error {
		if isIgnoredForSchedule(op) {
			return nil
		}
		if op.UnixTimeEndMs != 0 && match(op) {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		return nil
	})
	return lastRan, err
}

type repoTaskScheduleSpec struct {
	repoID         string
	taskLabel      string
	instanceScoped bool // true to ignore maintenance ops run by remote instances
	matchOp        func(*v1.Operation) bool
	getSchedule    func(*v1.Repo) *v1.Schedule
}

// resolveRepoTaskSchedule resolves the next scheduled run time for a repo-level maintenance task
// (prune, check, or scheduled forget). It stops on the newest matching maintenance op so that
// foundBackup reflects whether any non-pending, non-system-cancelled backup op (matching prior
// maintenance task semantics) exists since that run; if not, lastRan defaults to now.
func resolveRepoTaskSchedule(runner TaskRunner, spec repoTaskScheduleSpec, now time.Time) (time.Time, error) {
	repo, err := runner.GetRepo(spec.repoID)
	if err != nil {
		return time.Time{}, fmt.Errorf("get repo %v: %w", spec.repoID, err)
	}

	sched := spec.getSchedule(repo)
	if sched == nil {
		return time.Time{}, nil
	}

	query := oplog.Query{}.SetRepoGUID(repo.GetGuid()).SetReversed(true)
	if spec.instanceScoped {
		query = query.SetInstanceID(runner.InstanceID())
	}

	var lastRan time.Time
	var foundBackup bool
	if err := runner.QueryOperations(query, func(op *v1.Operation) error {
		if isIgnoredForSchedule(op) {
			return nil
		}
		if op.UnixTimeEndMs != 0 && spec.matchOp(op) {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		if _, ok := op.Op.(*v1.Operation_OperationBackup); ok {
			foundBackup = true
		}
		return nil
	}); err != nil {
		return time.Time{}, fmt.Errorf("finding last %s run time: %w", spec.taskLabel, err)
	} else if !foundBackup {
		lastRan = now
	}

	runAt, err := protoutil.ResolveSchedule(sched, lastRan, now)
	if errors.Is(err, protoutil.ErrScheduleDisabled) {
		return time.Time{}, nil
	} else if err != nil {
		return time.Time{}, fmt.Errorf("resolve schedule: %w", err)
	}
	return runAt, nil
}

type repoLogrefTaskSpec struct {
	task              Task
	op                *v1.Operation
	startHook         v1.Hook_Condition
	errorHook         v1.Hook_Condition
	successHook       v1.Hook_Condition
	label             string
	successHookErrMsg string
	attachLogref      func(op *v1.Operation, liveID string)
	exec              func(repo RepoOrchestrator, w io.Writer) error
	postSuccess       func()
}

// runRepoLogrefTask executes a repo-level streaming log operation (such as check or prune),
// handling error hooks, auto-unlock, logref creation, operation updates, and completion hooks.
func runRepoLogrefTask(ctx context.Context, runner TaskRunner, spec repoLogrefTaskSpec) error {
	notifyError := func(err error) error {
		return NotifyError(ctx, runner, spec.task.Name(), err, spec.errorHook)
	}

	repo, err := runner.GetRepoOrchestrator(spec.task.RepoID())
	if err != nil {
		return notifyError(fmt.Errorf("couldn't get repo %q: %w", spec.task.RepoID(), err))
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{spec.startHook}, HookVars{}); err != nil {
		return notifyError(fmt.Errorf("%s start hook: %w", spec.label, err))
	}

	if err := repo.UnlockIfAutoEnabled(ctx); err != nil {
		return notifyError(fmt.Errorf("auto unlock repo %q: %w", spec.task.RepoID(), err))
	}

	liveID, writer, err := runner.LogrefWriter()
	if err != nil {
		return notifyError(fmt.Errorf("create logref writer: %w", err))
	}
	defer writer.Close()
	spec.attachLogref(spec.op, liveID)

	if err := runner.UpdateOperation(spec.op); err != nil {
		return notifyError(fmt.Errorf("update operation: %w", err))
	}

	if err := spec.exec(repo, writer); err != nil {
		return notifyError(fmt.Errorf("%s: %w", spec.label, err))
	}

	if err := writer.Close(); err != nil {
		return notifyError(fmt.Errorf("close logref writer: %w", err))
	}

	if spec.postSuccess != nil {
		spec.postSuccess()
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{spec.successHook}, HookVars{}); err != nil {
		return PostCompletionHookError(runner.Logger(ctx), spec.successHookErrMsg, err)
	}

	return nil
}

// debouncedOpUpdater throttles asynchronous progress updates to the operation log
// while synchronizing reads/writes of the shared operation proto.
//
// Callers must be single-producer and perform all mutations through Update,
// ending with Wait before reading or mutating the operation directly.
type debouncedOpUpdater struct {
	wg       sync.WaitGroup
	lastSent time.Time
	interval time.Duration
	update   func() error
	onErr    func(error)
}

func newDebouncedOpUpdater(interval time.Duration, update func() error, onErr func(error)) *debouncedOpUpdater {
	return &debouncedOpUpdater{
		lastSent: time.Now(),
		interval: interval,
		update:   update,
		onErr:    onErr,
	}
}

// Update waits for any in-flight asynchronous update to finish reading the
// operation, invokes mutate, and triggers an asynchronous flush when mutate
// returns true and at least interval has elapsed since the previous flush.
func (d *debouncedOpUpdater) Update(mutate func() bool) {
	d.wg.Wait()
	if !mutate() {
		return
	}
	if time.Since(d.lastSent) < d.interval {
		return
	}
	d.lastSent = time.Now()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := d.update(); err != nil && d.onErr != nil {
			d.onErr(err)
		}
	}()
}

// Wait blocks until any pending asynchronous update finishes.
func (d *debouncedOpUpdater) Wait() {
	d.wg.Wait()
}
