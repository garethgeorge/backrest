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

	t.Run("skips flush when mutate returns false", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		updater := newDebouncedOpUpdater(0, func() error {
			calls.Add(1)
			return nil
		}, nil)

		updater.Update(func() bool { return false })
		updater.Wait()
		if calls.Load() != 0 {
			t.Fatalf("expected 0 flushes when mutate returns false, got %d", calls.Load())
		}
	})

	t.Run("synchronizes mutations, throttles bursts, and reports errors", func(t *testing.T) {
		t.Parallel()
		shared := 0
		var calls atomic.Int32
		var errCalls atomic.Int32
		wantErr := errors.New("flush failed")

		updater := newDebouncedOpUpdater(50*time.Millisecond, func() error {
			_ = shared // concurrent unsynchronized write would trip -race
			calls.Add(1)
			return wantErr
		}, func(err error) {
			if errors.Is(err, wantErr) {
				errCalls.Add(1)
			}
		})
		// Ensure first flush fires immediately without sleeping 50ms.
		updater.lastSent = time.Now().Add(-time.Second)

		for i := 0; i < 10; i++ {
			val := i + 1
			updater.Update(func() bool {
				shared = val
				return true
			})
		}
		updater.Wait()

		if calls.Load() == 0 || calls.Load() >= 10 {
			t.Fatalf("expected throttled flush count in (0, 10), got %d", calls.Load())
		}
		if errCalls.Load() != calls.Load() {
			t.Fatalf("expected onErr for each flush: got %d, want %d", errCalls.Load(), calls.Load())
		}
	})
}

func TestStatsTaskNextIsStatelessAndRespects24HourWindow(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64)}
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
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

	// Cancelled ops do not suppress scheduling, and Next is stateless.
	st, err := task.Next(fixedNow, runner)
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if st.Eq(NeverScheduledTask) || !st.RunAt.Equal(fixedNow) {
		t.Fatalf("expected first Next to schedule at %v, got %+v", fixedNow, st)
	}

	secondNow := fixedNow.Add(time.Minute)
	second, err := task.Next(secondNow, runner)
	if err != nil {
		t.Fatalf("second Next: %v", err)
	}
	if second.Eq(NeverScheduledTask) || !second.RunAt.Equal(secondNow) {
		t.Fatalf("expected stateless second Next to schedule at %v, got %+v", secondNow, second)
	}

	// Once a completed stats op exists in oplog, Next respects the 24h window.
	runner.ops = append(runner.ops, &v1.Operation{
		InstanceId:      "inst1",
		RepoGuid:        repo.Guid,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: fixedNow.UnixMilli(),
		UnixTimeEndMs:   fixedNow.UnixMilli(),
		Op:              &v1.Operation_OperationStats{},
	})

	withinWindow, err := task.Next(fixedNow.Add(12*time.Hour), runner)
	if err != nil {
		t.Fatalf("Next within 24h window: %v", err)
	}
	if !withinWindow.Eq(NeverScheduledTask) {
		t.Fatalf("expected NeverScheduledTask within 24h window, got %+v", withinWindow)
	}

	afterWindowTime := fixedNow.Add(24 * time.Hour)
	afterWindow, err := task.Next(afterWindowTime, runner)
	if err != nil {
		t.Fatalf("Next after 24h window: %v", err)
	}
	if afterWindow.Eq(NeverScheduledTask) || !afterWindow.RunAt.Equal(afterWindowTime) {
		t.Fatalf("expected schedule after 24h window at %v, got %+v", afterWindowTime, afterWindow)
	}
}

func TestTaskRequiresPlanInConfig(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64)}
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name             string
		task             Task
		wantRequiresPlan bool
	}{
		{"backup requires plan", NewOneoffBackupTask(repo, &v1.Plan{Id: "plan1", Repo: repo.Id}, fixedNow, false), true},
		{"restore is plan-optional", NewOneoffRestoreTask(repo, "deleted-plan", 0, fixedNow, "snap1", "/", "/tmp"), false},
		{"forget_snapshot is plan-optional", NewOneoffForgetSnapshotTask(repo, "deleted-plan", 0, fixedNow, "snap1"), false},
		{"run_command is plan-optional", NewOneoffRunCommandTask(repo, "deleted-plan", 0, fixedNow, "snapshots"), false},
		{"prune is plan-optional", NewPruneTask(repo, "deleted-plan", false), false},
		{"check is plan-optional", NewCheckTask(repo, "deleted-plan", false), false},
		{"scheduled_forget is plan-optional", NewScheduledForgetTask(repo, "deleted-plan", false), false},
		{"stats is plan-optional", NewStatsTask(repo, "deleted-plan", false), false},
		{"collect_garbage has no plan", NewCollectGarbageTask(nil), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.task.RequiresPlanInConfig(); got != tc.wantRequiresPlan {
				t.Fatalf("RequiresPlanInConfig() = %v, want %v", got, tc.wantRequiresPlan)
			}
		})
	}
}

func TestResolveRepoTaskScheduleErrors(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	validRepo := &v1.Repo{
		Id:   "repo1",
		Guid: strings.Repeat("a", 64),
		PrunePolicy: &v1.PrunePolicy{
			Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}},
		},
	}
	badCronRepo := &v1.Repo{
		Id:   "repo1",
		Guid: strings.Repeat("a", 64),
		PrunePolicy: &v1.PrunePolicy{
			Schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "not a valid cron"}},
		},
	}

	cases := []struct {
		name      string
		runner    *stubTaskRunner
		wantSubstr string
	}{
		{
			name:       "GetRepo error propagates",
			runner:     &stubTaskRunner{getRepoErr: errors.New("repo missing")},
			wantSubstr: "repo missing",
		},
		{
			name:       "QueryOperations error propagates",
			runner:     &stubTaskRunner{repo: validRepo, queryErr: errors.New("oplog read failed")},
			wantSubstr: "oplog read failed",
		},
		{
			name:       "invalid schedule error propagates",
			runner:     &stubTaskRunner{repo: badCronRepo},
			wantSubstr: "resolve schedule",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := resolveRepoTaskSchedule(tc.runner, repoTaskScheduleSpec{
				repoID:         "repo1",
				taskLabel:      "prune",
				instanceScoped: true,
				matchOp:        func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationPrune); return ok },
				getSchedule:    func(r *v1.Repo) *v1.Schedule { return r.GetPrunePolicy().GetSchedule() },
			}, fixedNow)
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("resolveRepoTaskSchedule() err = %v, want substring %q", err, tc.wantSubstr)
			}
		})
	}
}

func TestResolveRepoTaskScheduleIgnoresDryRunBackups(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64), PrunePolicy: &v1.PrunePolicy{Schedule: &v1.Schedule{Clock: v1.Schedule_CLOCK_LAST_RUN_TIME, Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}}}}
	runner := &stubTaskRunner{
		instanceID: "inst1", repo: repo,
		ops: []*v1.Operation{{InstanceId: "inst1", RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: "plan1", Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeEndMs: now.Add(-time.Hour).UnixMilli(), Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{DryRun: true}}}},
	}
	st, err := NewPruneTask(repo, PlanForSystemTasks, false).Next(now, runner)
	if err != nil || !st.RunAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("Next = (%v, %v), want %v", st.RunAt, err, now.Add(24*time.Hour))
	}
}

type stubTaskRunner struct {
	instanceID string
	repo       *v1.Repo
	getRepoErr error
	ops        []*v1.Operation
	queryErr   error
}

var _ ScheduleContext = &stubTaskRunner{}

func (s *stubTaskRunner) InstanceID() string { return s.instanceID }

func (s *stubTaskRunner) GetRepo(string) (*v1.Repo, error) {
	if s.getRepoErr != nil {
		return nil, s.getRepoErr
	}
	return s.repo, nil
}

func (s *stubTaskRunner) GetPlan(string) (*v1.Plan, error) { return nil, errors.New("plan not found") }

func (s *stubTaskRunner) PlanPausedUntil(string) time.Time { return time.Time{} }

func (s *stubTaskRunner) RescheduleAfter() time.Time { return time.Time{} }

func (s *stubTaskRunner) QueryOperations(_ oplog.Query, fn func(*v1.Operation) error) error {
	if s.queryErr != nil {
		return s.queryErr
	}
	for _, op := range s.ops {
		if err := fn(op); err != nil {
			if errors.Is(err, oplog.ErrStopIteration) {
				return nil
			}
			return err
		}
	}
	return nil
}
