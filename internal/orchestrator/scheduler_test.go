package orchestrator

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func TestSchedulerOneoffLifecycle(t *testing.T) {
	t.Parallel()

	exec, opLog := newTestExecutor(t)
	sched := newTaskScheduler(exec, opLog, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sched.RunLoop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		sched.Shutdown(ctx)
		<-done
	})

	var runs atomic.Int32
	cbErr := make(chan error, 1)
	opID, err := sched.Schedule(makeOpOneoffTask("oneoff", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
		runs.Add(1)
		return nil
	}), tasks.TaskPriorityInteractive, func(err error) { cbErr <- err })
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}

	select {
	case err := <-cbErr:
		if err != nil {
			t.Fatalf("unexpected callback error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for oneoff callback")
	}

	if runs.Load() != 1 {
		t.Fatalf("expected 1 run, got %d", runs.Load())
	}
	op, err := opLog.Get(opID)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if op.Status != v1.OperationStatus_STATUS_SUCCESS {
		t.Fatalf("expected STATUS_SUCCESS, got %v", op.Status)
	}
	if len(sched.QueuedEntries()) != 0 {
		t.Fatalf("expected empty queue after oneoff, got %d", len(sched.QueuedEntries()))
	}
}

func TestSchedulerGeneralizedManagedActiveTrackingForPruneAndCheck(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}
	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)

	// Mark prune and check overdue so both are queued in the past.
	past := time.Now().Add(-48 * time.Hour)
	for _, op := range []*v1.Operation{
		{
			InstanceId:      cfg.Instance,
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: past.UnixMilli(),
			UnixTimeEndMs:   past.Add(time.Minute).UnixMilli(),
			Op:              &v1.Operation_OperationPrune{OperationPrune: &v1.OperationPrune{}},
		},
		{
			InstanceId:      cfg.Instance,
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: past.UnixMilli(),
			UnixTimeEndMs:   past.Add(time.Minute).UnixMilli(),
			Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		},
	} {
		if err := opLog.Add(op); err != nil {
			t.Fatalf("opLog.Add: %v", err)
		}
	}

	if err := orch.ScheduleDefaultTasks(cfg); err != nil {
		t.Fatalf("ScheduleDefaultTasks: %v", err)
	}

	findQueued := func(taskType string) []scheduledEntry {
		var out []scheduledEntry
		for _, e := range orch.scheduler.QueuedEntries() {
			if e.Task.Type() == taskType {
				out = append(out, e)
			}
		}
		return out
	}

	prunes := findQueued(tasks.TaskTypePrune)
	checks := findQueued(tasks.TaskTypeCheck)
	if len(prunes) != 1 || len(checks) != 1 {
		t.Fatalf("expected 1 prune and 1 check, got prune=%d check=%d", len(prunes), len(checks))
	}

	// Simulate prune dequeued & actively running while check remains queued.
	activePrune := prunes[0]
	orch.scheduler.queue.Remove(activePrune)

	if err := orch.ScheduleDefaultTasks(cfg); err != nil {
		t.Fatalf("ScheduleDefaultTasks during active prune: %v", err)
	}
	if got := len(findQueued(tasks.TaskTypePrune)); got != 0 {
		t.Fatalf("expected 0 queued prunes while active prune is running, got %d", got)
	}
	if got := len(findQueued(tasks.TaskTypeCheck)); got != 1 {
		t.Fatalf("expected 1 queued check after reset, got %d", got)
	}

	// Completing active prune schedules exactly one next prune.
	finished := time.Now()
	activePrune.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	activePrune.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := opLog.Update(activePrune.Op); err != nil {
		t.Fatalf("opLog.Update: %v", err)
	}
	completeForTest(orch, &activePrune, nil, nil)
	if got := len(findQueued(tasks.TaskTypePrune)); got != 1 {
		t.Fatalf("expected 1 queued prune after completion, got %d", got)
	}
}

func TestSchedulerRetryDeferredCallbacksAndTerminalFinalization(t *testing.T) {
	t.Parallel()

	t.Run("retries once with backoff then fires callback once on terminal success", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		sched := newTaskScheduler(exec, opLog, nil)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			sched.RunLoop(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			sched.Shutdown(ctx)
			<-done
		})

		var attempts atomic.Int32
		cbCh := make(chan error, 2)
		opID, err := sched.Schedule(makeOpOneoffTask("retry-then-ok", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			if attempts.Add(1) == 1 {
				return &tasks.TaskRetryError{
					Err:     errors.New("temporary"),
					Backoff: func(attempt int) time.Duration { return 20 * time.Millisecond },
				}
			}
			return nil
		}), tasks.TaskPriorityInteractive, func(err error) { cbCh <- err })
		if err != nil {
			t.Fatalf("Schedule: %v", err)
		}

		select {
		case err := <-cbCh:
			if err != nil {
				t.Fatalf("expected nil callback error, got %v", err)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for retried task callback")
		}
		if attempts.Load() != 2 {
			t.Fatalf("expected 2 attempts, got %d", attempts.Load())
		}
		op, err := opLog.Get(opID)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if op.Status != v1.OperationStatus_STATUS_SUCCESS {
			t.Fatalf("expected STATUS_SUCCESS, got %v", op.Status)
		}
	})

	t.Run("disallowed retry finalizes op as STATUS_ERROR instead of leaving STATUS_PENDING", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		sched := newTaskScheduler(exec, opLog, nil)

		// Sync with a config containing repo1, then schedule a one-off task on repo1.
		repo1 := &v1.Repo{Id: "repo1", Guid: "guid-1"}
		cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}
		specs, err := BuildConfigTasks(cfg, nil)
		if err != nil {
			t.Fatalf("BuildConfigTasks: %v", err)
		}
		if err := sched.SyncManaged(specs, cfg); err != nil {
			t.Fatalf("SyncManaged: %v", err)
		}

		started := make(chan struct{})
		release := make(chan struct{})
		cbCh := make(chan error, 1)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			sched.RunLoop(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			sched.Shutdown(ctx)
			<-done
		})

		opID, err := sched.Schedule(makeOpOneoffTask("removed-midrun", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			close(started)
			<-release
			return &tasks.TaskRetryError{
				Err:     errors.New("transient"),
				Backoff: func(int) time.Duration { return time.Millisecond },
			}
		}), tasks.TaskPriorityInteractive, func(err error) { cbCh <- err })
		if err != nil {
			t.Fatalf("Schedule: %v", err)
		}

		<-started
		// Remove repo1 while attempt 1 is in progress.
		emptyCfg := &v1.Config{Instance: "inst1"}
		emptySpecs, _ := BuildConfigTasks(emptyCfg, nil)
		if err := sched.SyncManaged(emptySpecs, emptyCfg); err != nil {
			t.Fatalf("SyncManaged(empty): %v", err)
		}
		close(release)

		select {
		case err := <-cbCh:
			var retryErr *tasks.TaskRetryError
			if !errors.As(err, &retryErr) {
				t.Fatalf("expected TaskRetryError to callback, got %v", err)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for unretryable callback")
		}

		op, err := opLog.Get(opID)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if op.Status != v1.OperationStatus_STATUS_ERROR {
			t.Fatalf("expected terminal STATUS_ERROR when retry is disallowed, got %v", op.Status)
		}
	})
}
