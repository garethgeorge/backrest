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

// findLastCompletedOpTime scans oplog in reverse order for the most recent
// non-pending, non-system-cancelled operation with non-zero UnixTimeEndMs matching match.
func findLastCompletedOpTime(sc ScheduleContext, query oplog.Query, match func(*v1.Operation) bool) (time.Time, error) {
	var lastRan time.Time
	err := sc.QueryOperations(query.SetReversed(true), func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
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

// resolveRepoTaskSchedule resolves the next scheduled run time for a repo-level maintenance task
// (prune, check, or scheduled forget). If no backup exists in the repo, lastRan defaults to now.
func resolveRepoTaskSchedule(
	sc ScheduleContext,
	repoID, taskLabel string,
	instanceScoped bool,
	matchOp func(*v1.Operation) bool,
	getSchedule func(*v1.Repo) *v1.Schedule,
	now time.Time,
) (time.Time, error) {
	repo, err := sc.GetRepo(repoID)
	if err != nil {
		return time.Time{}, fmt.Errorf("get repo %v: %w", repoID, err)
	}

	sched := getSchedule(repo)
	if sched == nil {
		return time.Time{}, nil
	}

	query := oplog.Query{}.SetRepoGUID(repo.GetGuid()).SetReversed(true)
	if instanceScoped {
		// Ignore maintenance operations executed by remote instances when configured to scope per-instance.
		query = query.SetInstanceID(sc.InstanceID())
	}

	var lastRan time.Time
	var foundBackup bool
	if err := sc.QueryOperations(query, func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			return nil
		}
		if op.UnixTimeEndMs != 0 && matchOp(op) {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		if _, ok := op.Op.(*v1.Operation_OperationBackup); ok {
			foundBackup = true
		}
		return nil
	}); err != nil {
		return time.Time{}, fmt.Errorf("finding last %s run time: %w", taskLabel, err)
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

// runRepoLogrefTask executes a repo-level streaming log operation (such as check or prune),
// handling error hooks, auto-unlock, logref creation, operation updates, and completion hooks.
func runRepoLogrefTask(
	ctx context.Context,
	runner TaskRunner,
	t Task,
	op *v1.Operation,
	startHook, errorHook, successHook v1.Hook_Condition,
	label, successHookErrMsg string,
	attachLogref func(op *v1.Operation, liveID string),
	exec func(repo RepoOrchestrator, w io.Writer) error,
	postSuccess func(),
) error {
	notifyError := func(err error) error {
		return NotifyError(ctx, runner, t.Name(), err, errorHook)
	}

	repo, err := runner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return notifyError(fmt.Errorf("couldn't get repo %q: %w", t.RepoID(), err))
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{startHook}, HookVars{}); err != nil {
		return notifyError(fmt.Errorf("%s start hook: %w", label, err))
	}

	if err := repo.UnlockIfAutoEnabled(ctx); err != nil {
		return notifyError(fmt.Errorf("auto unlock repo %q: %w", t.RepoID(), err))
	}

	liveID, writer, err := runner.LogrefWriter()
	if err != nil {
		return notifyError(fmt.Errorf("create logref writer: %w", err))
	}
	defer writer.Close()
	attachLogref(op, liveID)

	if err := runner.UpdateOperation(op); err != nil {
		return notifyError(fmt.Errorf("update operation: %w", err))
	}

	if err := exec(repo, writer); err != nil {
		return notifyError(fmt.Errorf("%s: %w", label, err))
	}

	if err := writer.Close(); err != nil {
		return notifyError(fmt.Errorf("close logref writer: %w", err))
	}

	if postSuccess != nil {
		postSuccess()
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{successHook}, HookVars{}); err != nil {
		return PostCompletionHookError(runner.Logger(ctx), successHookErrMsg, err)
	}

	return nil
}

// debouncedOpUpdater throttles asynchronous progress updates to the operation log
// while synchronizing reads/writes of the shared operation proto.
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

// BeforeMutate waits for any in-flight asynchronous update to finish reading the operation.
func (d *debouncedOpUpdater) BeforeMutate() {
	d.wg.Wait()
}

// MaybeFlush triggers an asynchronous update if at least interval has elapsed since the last one.
func (d *debouncedOpUpdater) MaybeFlush() {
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
