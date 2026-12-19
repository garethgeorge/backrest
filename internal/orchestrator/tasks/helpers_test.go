package tasks

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
)

func TestDebouncedOpUpdater(t *testing.T) {
	t.Parallel()

	t.Run("synchronizes mutations and skips flush when false", func(t *testing.T) {
		t.Parallel()
		shared := 0
		var calls atomic.Int32
		var errCalls atomic.Int32
		wantErr := errors.New("flush failed")

		updater := newDebouncedOpUpdater(5*time.Millisecond, func() error {
			// Concurrent mutation without Update would trip -race.
			_ = shared
			calls.Add(1)
			return wantErr
		}, func(err error) {
			if errors.Is(err, wantErr) {
				errCalls.Add(1)
			}
		})
		// Allow the first Update to flush immediately.
		updater.lastSent = time.Now().Add(-time.Second)

		updater.Update(func() bool {
			shared = 1
			return false
		})
		updater.Wait()
		if calls.Load() != 0 {
			t.Fatalf("expected 0 flushes when mutate returns false, got %d", calls.Load())
		}

		for i := 0; i < 10; i++ {
			val := i + 2
			updater.Update(func() bool {
				shared = val
				return true
			})
			time.Sleep(time.Millisecond)
		}
		updater.Wait()

		if calls.Load() == 0 {
			t.Fatalf("expected at least 1 flush, got 0")
		}
		if calls.Load() >= 10 {
			t.Fatalf("expected throttling (<10 flushes), got %d", calls.Load())
		}
		if errCalls.Load() != calls.Load() {
			t.Fatalf("expected onErr for each flush: got %d, want %d", errCalls.Load(), calls.Load())
		}
	})
}

func TestStatsTaskDoesNotRescheduleAfterFirstNext(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64)}
	runner := &stubTaskRunner{
		instanceID: "inst1",
		ops: []*v1.Operation{
			{
				InstanceId: "inst1",
				RepoGuid:   repo.Guid,
				Status:     v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
				Op:         &v1.Operation_OperationStats{},
			},
		},
	}

	task := NewStatsTask(repo, PlanForSystemTasks, false)
	now := time.Now()

	st, err := task.Next(now, runner)
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if st.Eq(NeverScheduledTask) {
		t.Fatalf("expected first Next to schedule stats task")
	}

	// Simulate CancelOperation / handleCompletion calling Next again after
	// STATUS_SYSTEM_CANCELLED was recorded.
	second, err := task.Next(now.Add(time.Minute), runner)
	if err != nil {
		t.Fatalf("second Next: %v", err)
	}
	if !second.Eq(NeverScheduledTask) {
		t.Fatalf("expected second Next to return NeverScheduledTask, got %+v", second)
	}
}

func TestRepoOnlyTasksArePlanOptional(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64)}
	now := time.Now()
	cases := []struct {
		name string
		task Task
	}{
		{"restore", NewOneoffRestoreTask(repo, "deleted-plan", 0, now, "snap1", "/", "/tmp")},
		{"forget_snapshot", NewOneoffForgetSnapshotTask(repo, "deleted-plan", 0, now, "snap1")},
		{"run_command", NewOneoffRunCommandTask(repo, "deleted-plan", 0, now, "snapshots")},
		{"prune", NewPruneTask(repo, "deleted-plan", false)},
		{"check", NewCheckTask(repo, "deleted-plan", false)},
		{"scheduled_forget", NewScheduledForgetTask(repo, "deleted-plan", false)},
		{"stats", NewStatsTask(repo, "deleted-plan", false)},
	}
	for _, tc := range cases {
		if tc.task.RequiresPlanInConfig() {
			t.Errorf("%s: expected RequiresPlanInConfig() == false", tc.name)
		}
	}

	backup := NewOneoffBackupTask(repo, &v1.Plan{Id: "plan1", Repo: repo.Id}, now, false)
	if !backup.RequiresPlanInConfig() {
		t.Errorf("backup: expected RequiresPlanInConfig() == true")
	}
}

type stubTaskRunner struct {
	TaskRunner
	instanceID string
	ops        []*v1.Operation
}

func (s *stubTaskRunner) InstanceID() string { return s.instanceID }

func (s *stubTaskRunner) QueryOperations(_ oplog.Query, fn func(*v1.Operation) error) error {
	for _, op := range s.ops {
		if err := fn(op); err != nil {
			return err
		}
	}
	return nil
}
