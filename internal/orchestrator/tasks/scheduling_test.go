package tasks

import (
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"google.golang.org/protobuf/proto"
)

func TestScheduling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping test on windows")
	}

	os.Setenv("TZ", "America/Los_Angeles")
	defer os.Unsetenv("TZ")

	cfg := &v1.Config{
		Instance: "instance1",
		Repos: []*v1.Repo{
			{
				Id:   "repo1",
				Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
			},
			{
				Id:   "repo-absolute",
				Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				CheckPolicy: &v1.CheckPolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_MaxFrequencyHours{
							MaxFrequencyHours: 1,
						},
					},
				},
				PrunePolicy: &v1.PrunePolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_MaxFrequencyHours{
							MaxFrequencyHours: 1,
						},
					},
				},
			},
			{
				Id:   "repo-relative",
				Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				CheckPolicy: &v1.CheckPolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_MaxFrequencyHours{
							MaxFrequencyHours: 1,
						},
						Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
					},
				},
				PrunePolicy: &v1.PrunePolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_MaxFrequencyHours{
							MaxFrequencyHours: 1,
						},
						Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
					},
				},
			},
			{
				Id:   "repo-relative-cron",
				Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				CheckPolicy: &v1.CheckPolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_Cron{
							Cron: "0 0 1 * *",
						},
						Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
					},
				},
				PrunePolicy: &v1.PrunePolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_Cron{
							Cron: "0 0 1 * *",
						},
						Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
					},
				},
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_Cron{
							Cron: "0 0 1 * *",
						},
						Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
					},
					Retention: &v1.RetentionPolicy{
						Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id: "plan-cron",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{
						Cron: "0 0 * * *", // every day at midnight
					},
					Clock: v1.Schedule_CLOCK_LOCAL,
				},
			},
			{
				Id: "plan-cron-utc",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{
						Cron: "0 0 * * *", // every day at midnight
					},
					Clock: v1.Schedule_CLOCK_UTC,
				},
			},
			{
				Id: "plan-cron-since-last-run",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{
						Cron: "0 0 * * *", // every day at midnight
					},
					Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
			},
			{
				Id: "plan-max-frequency-days",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyDays{
						MaxFrequencyDays: 1,
					},
					Clock: v1.Schedule_CLOCK_LOCAL,
				},
			},
			{
				Id: "plan-min-days-since-last-run",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyDays{
						MaxFrequencyDays: 1,
					},
					Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
			},
			{
				Id: "plan-max-frequency-hours",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{
						MaxFrequencyHours: 1,
					},
				},
			},
			{
				Id: "plan-min-hours-since-last-run",
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{
						MaxFrequencyHours: 1,
					},
					Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
			},
		},
	}

	repo1 := config.FindRepo(cfg, "repo1")
	repoAbsolute := config.FindRepo(cfg, "repo-absolute")
	repoRelative := config.FindRepo(cfg, "repo-relative")
	repoRelativeCron := config.FindRepo(cfg, "repo-relative-cron")
	if repoAbsolute == nil || repoRelative == nil || repoRelativeCron == nil || repo1 == nil {
		t.Fatalf("test config declaration error")
	}

	now := time.Unix(100000, 0) // 1000 seconds after the epoch as an arbitrary time for the test
	farFuture := time.Unix(999999, 0)

	tests := []struct {
		name     string
		task     Task
		ops      []*v1.Operation // operations in the log
		wantTime time.Time       // time to run the next task
	}{
		{
			name: "backup schedule max frequency days",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-max-frequency-days")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-max-frequency-days",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now.Add(time.Hour * 24),
		},
		{
			name: "backup schedule min days since last run",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-min-days-since-last-run")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-min-days-since-last-run",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: farFuture.Add(time.Hour * 24),
		},
		{
			name: "backup schedule max frequency hours",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-max-frequency-hours")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-max-frequency-hours",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now.Add(time.Hour),
		},
		{
			name: "backup schedule min hours since last run",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-min-hours-since-last-run")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-min-hours-since-last-run",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: farFuture.Add(time.Hour),
		},
		{
			name: "backup schedule cron",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-cron")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-cron",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: mustParseTime(t, "1970-01-02T00:00:00-08:00"),
		},
		{
			name: "backup schedule cron utc",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-cron-utc")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-cron-utc",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			// now is 1970-01-02T03:46:40Z, so the next UTC midnight is the 3rd.
			// This must differ from the CLOCK_LOCAL case above: under TZ=America/Los_Angeles
			// a UTC-clock schedule fires on UTC wall-clock, not local wall-clock.
			wantTime: mustParseTime(t, "1970-01-03T00:00:00Z"),
		},
		{
			name: "backup schedule cron since last run",
			task: NewScheduledBackupTask(config.FindRepo(cfg, "repo1"), config.FindPlan(cfg, "plan-cron-since-last-run")),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo1",
					RepoGuid:   repo1.Guid,
					PlanId:     "plan-cron-since-last-run",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: mustParseTime(t, "1970-01-13T00:00:00-08:00"),
		},
		{
			name: "check schedule absolute",
			task: NewCheckTask(repoAbsolute, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-absolute",
					RepoGuid:   repoAbsolute.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationCheck{
						OperationCheck: &v1.OperationCheck{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now.Add(time.Hour),
		},
		{
			name: "check schedule relative no backup yet",
			task: NewCheckTask(repoRelative, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationCheck{
						OperationCheck: &v1.OperationCheck{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now.Add(time.Hour),
		},
		{
			name: "check schedule relative",
			task: NewCheckTask(repoRelative, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationCheck{
						OperationCheck: &v1.OperationCheck{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: farFuture.Add(time.Hour),
		},
		{
			name: "prune schedule absolute",
			task: NewPruneTask(repoAbsolute, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-absolute",
					RepoGuid:   repoAbsolute.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationPrune{
						OperationPrune: &v1.OperationPrune{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now.Add(time.Hour),
		},
		{
			name: "prune schedule relative no backup yet",
			task: NewPruneTask(repoRelative, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationPrune{
						OperationPrune: &v1.OperationPrune{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now.Add(time.Hour),
		},
		{
			name: "prune schedule relative",
			task: NewPruneTask(repoRelative, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationPrune{
						OperationPrune: &v1.OperationPrune{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: farFuture.Add(time.Hour),
		},
		{
			name: "prune schedule relative cron with backup and no prior prune",
			task: NewPruneTask(repoRelativeCron, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative-cron",
					RepoGuid:   repoRelativeCron.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now,
		},
		{
			name: "check schedule relative cron with backup and no prior check",
			task: NewCheckTask(repoRelativeCron, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative-cron",
					RepoGuid:   repoRelativeCron.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now,
		},
		{
			name: "forget schedule relative cron with backup and no prior forget",
			task: NewScheduledForgetTask(repoRelativeCron, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative-cron",
					RepoGuid:   repoRelativeCron.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now,
		},
		{
			name:     "prune schedule relative cron no backup yet",
			task:     NewPruneTask(repoRelativeCron, "_system_", false),
			ops:      nil,
			wantTime: mustParseTime(t, "1970-02-01T00:00:00-08:00"),
		},
		{
			name: "prune schedule relative interval with backup and no prior prune",
			task: NewPruneTask(repoRelative, "_system_", false),
			ops: []*v1.Operation{
				{
					InstanceId: "instance1",
					RepoId:     "repo-relative",
					RepoGuid:   repoRelative.Guid,
					PlanId:     "_system_",
					Op: &v1.Operation_OperationBackup{
						OperationBackup: &v1.OperationBackup{},
					},
					UnixTimeStartMs: 1000,
					UnixTimeEndMs:   farFuture.UnixMilli(),
				},
			},
			wantTime: now,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opstore, err := sqlitestore.NewMemorySqliteStore(t)
			if err != nil {
				t.Fatalf("failed to create opstore: %v", err)
			}
			for _, op := range tc.ops {
				if err := opstore.Add(op); err != nil {
					t.Fatalf("failed to add operation to opstore: %v", err)
				}
			}

			log, err := oplog.NewOpLog(opstore)
			if err != nil {
				t.Fatalf("failed to create oplog: %v", err)
			}

			runner := newTestTaskRunner(t, cfg, log)

			st, err := tc.task.Next(now, runner)
			if err != nil {
				t.Fatalf("failed to get next task: %v", err)
			}

			if !st.RunAt.Equal(tc.wantTime) {
				t.Errorf("got run at %v, want %v", st.RunAt.Format(time.RFC3339), tc.wantTime.Format(time.RFC3339))
			}
		})
	}
}

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("failed to parse time: %v", err)
	}
	return tm
}

func TestTaskNextUsesPassedClockAndSkipsSystemCancelled(t *testing.T) {
	t.Parallel()

	now := time.Date(2020, 6, 1, 12, 0, 0, 0, time.UTC)
	repo := &v1.Repo{
		Id:   "repo1",
		Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		ForgetPolicy: &v1.ForgetPolicy{
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 4},
				Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
			},
		},
	}
	plan := &v1.Plan{
		Id:   "plan1",
		Repo: repo.Id,
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 2},
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
		},
	}
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{plan},
	}

	newRunnerWithOps := func(t *testing.T, ops ...*v1.Operation) *testTaskRunner {
		t.Helper()
		opstore, err := sqlitestore.NewMemorySqliteStore(t)
		if err != nil {
			t.Fatalf("NewMemorySqliteStore: %v", err)
		}
		for _, op := range ops {
			if err := opstore.Add(op); err != nil {
				t.Fatalf("opstore.Add: %v", err)
			}
		}
		log, err := oplog.NewOpLog(opstore)
		if err != nil {
			t.Fatalf("NewOpLog: %v", err)
		}
		return newTestTaskRunner(t, cfg, log)
	}

	t.Run("scheduled backup uses now instead of wall clock when no prior backup", func(t *testing.T) {
		t.Parallel()
		runner := newRunnerWithOps(t)
		st, err := NewScheduledBackupTask(repo, plan).Next(now, runner)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		want := now.Add(2 * time.Hour)
		if !st.RunAt.Equal(want) {
			t.Fatalf("RunAt = %v, want %v", st.RunAt, want)
		}
	})

	t.Run("oneoff backup honors explicit at timestamp and falls back to now when zero", func(t *testing.T) {
		t.Parallel()
		runner := newRunnerWithOps(t)
		explicit := now.Add(15 * time.Minute)
		st, err := NewOneoffBackupTask(repo, plan, explicit, false).Next(now, runner)
		if err != nil {
			t.Fatalf("Next(explicit): %v", err)
		}
		if !st.RunAt.Equal(explicit) {
			t.Fatalf("RunAt = %v, want %v", st.RunAt, explicit)
		}

		stZero, err := NewOneoffBackupTask(repo, plan, time.Time{}, false).Next(now, runner)
		if err != nil {
			t.Fatalf("Next(zero): %v", err)
		}
		if !stZero.RunAt.Equal(now) {
			t.Fatalf("RunAt(zero) = %v, want %v", stZero.RunAt, now)
		}
	})

	t.Run("scheduled forget skips STATUS_SYSTEM_CANCELLED", func(t *testing.T) {
		t.Parallel()
		oldSuccess := now.Add(-3 * time.Hour)
		backupAt := now.Add(-2 * time.Hour)
		cancelledAt := now.Add(-30 * time.Minute)
		runner := newRunnerWithOps(t,
			&v1.Operation{
				InstanceId:      cfg.Instance,
				RepoId:          repo.Id,
				RepoGuid:        repo.Guid,
				PlanId:          PlanForSystemTasks,
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: oldSuccess.Add(-time.Minute).UnixMilli(),
				UnixTimeEndMs:   oldSuccess.UnixMilli(),
				Op:              &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}},
			},
			&v1.Operation{
				InstanceId:      cfg.Instance,
				RepoId:          repo.Id,
				RepoGuid:        repo.Guid,
				PlanId:          plan.Id,
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: backupAt.Add(-time.Minute).UnixMilli(),
				UnixTimeEndMs:   backupAt.UnixMilli(),
				Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
			},
			&v1.Operation{
				InstanceId:      cfg.Instance,
				RepoId:          repo.Id,
				RepoGuid:        repo.Guid,
				PlanId:          PlanForSystemTasks,
				Status:          v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
				UnixTimeStartMs: cancelledAt.Add(-time.Minute).UnixMilli(),
				UnixTimeEndMs:   cancelledAt.UnixMilli(),
				Op:              &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}},
			},
		)

		st, err := NewScheduledForgetTask(repo, PlanForSystemTasks, false).Next(now, runner)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		want := oldSuccess.Add(4 * time.Hour)
		if !st.RunAt.Equal(want) {
			t.Fatalf("RunAt = %v, want %v (system-cancelled forget must be ignored)", st.RunAt, want)
		}
	})

	t.Run("stats uses now.Sub(lastRan) instead of wall clock", func(t *testing.T) {
		t.Parallel()
		recent := now.Add(-12 * time.Hour)
		runnerRecent := newRunnerWithOps(t, &v1.Operation{
			InstanceId:      cfg.Instance,
			RepoId:          repo.Id,
			RepoGuid:        repo.Guid,
			PlanId:          PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: recent.Add(-time.Minute).UnixMilli(),
			UnixTimeEndMs:   recent.UnixMilli(),
			Op:              &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{}},
		})
		st, err := NewStatsTask(repo, PlanForSystemTasks, false).Next(now, runnerRecent)
		if err != nil {
			t.Fatalf("Next(recent): %v", err)
		}
		if !st.Eq(NeverScheduledTask) {
			t.Fatalf("expected NeverScheduledTask for stats 12h before passed now, got %+v", st)
		}

		old := now.Add(-24 * time.Hour)
		runnerOld := newRunnerWithOps(t, &v1.Operation{
			InstanceId:      cfg.Instance,
			RepoId:          repo.Id,
			RepoGuid:        repo.Guid,
			PlanId:          PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: old.Add(-time.Minute).UnixMilli(),
			UnixTimeEndMs:   old.UnixMilli(),
			Op:              &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{}},
		})
		stOld, err := NewStatsTask(repo, PlanForSystemTasks, false).Next(now, runnerOld)
		if err != nil {
			t.Fatalf("Next(old): %v", err)
		}
		if !stOld.RunAt.Equal(now) {
			t.Fatalf("RunAt = %v, want %v", stOld.RunAt, now)
		}
	})
}

func TestSchedulingMatrix(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	pastEnd := now.Add(-48 * time.Hour)
	olderEnd := now.Add(-96 * time.Hour)

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	const (
		instanceID = "instance1"
		repoID     = "matrix-repo"
		planID     = "matrix-plan"
	)

	makeOp := func(opType string, status v1.OperationStatus, start, end time.Time) *v1.Operation {
		op := &v1.Operation{
			InstanceId:      instanceID,
			RepoId:          repoID,
			RepoGuid:        repoGUID,
			PlanId:          PlanForSystemTasks,
			Status:          status,
			UnixTimeStartMs: start.UnixMilli(),
		}
		if !end.IsZero() {
			op.UnixTimeEndMs = end.UnixMilli()
		}
		switch opType {
		case "backup":
			op.PlanId = planID
			op.Op = &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}
		case "prune":
			op.Op = &v1.Operation_OperationPrune{OperationPrune: &v1.OperationPrune{}}
		case "check":
			op.Op = &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}}
		case "forget":
			op.Op = &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}
		default:
			t.Fatalf("unknown op type %q", opType)
		}
		return op
	}

	states := []struct {
		name string
		ops  []*v1.Operation
	}{
		{
			name: "empty",
			ops:  nil,
		},
		{
			name: "backup_only",
			ops: []*v1.Operation{
				makeOp("backup", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
			},
		},
		{
			name: "maintenance_only",
			ops: []*v1.Operation{
				makeOp("prune", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("check", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("forget", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
			},
		},
		{
			name: "maintenance_then_backup",
			ops: []*v1.Operation{
				makeOp("prune", v1.OperationStatus_STATUS_SUCCESS, olderEnd.Add(-time.Minute), olderEnd),
				makeOp("check", v1.OperationStatus_STATUS_SUCCESS, olderEnd.Add(-time.Minute), olderEnd),
				makeOp("forget", v1.OperationStatus_STATUS_SUCCESS, olderEnd.Add(-time.Minute), olderEnd),
				makeOp("backup", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
			},
		},
		{
			name: "backup_then_maintenance",
			ops: []*v1.Operation{
				makeOp("backup", v1.OperationStatus_STATUS_SUCCESS, olderEnd.Add(-time.Minute), olderEnd),
				makeOp("prune", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("check", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("forget", v1.OperationStatus_STATUS_SUCCESS, pastEnd.Add(-time.Minute), pastEnd),
			},
		},
		{
			name: "pending_and_cancelled_only",
			ops: []*v1.Operation{
				makeOp("backup", v1.OperationStatus_STATUS_PENDING, now, time.Time{}),
				makeOp("prune", v1.OperationStatus_STATUS_PENDING, now, time.Time{}),
				makeOp("check", v1.OperationStatus_STATUS_PENDING, now, time.Time{}),
				makeOp("forget", v1.OperationStatus_STATUS_PENDING, now, time.Time{}),
				makeOp("backup", v1.OperationStatus_STATUS_SYSTEM_CANCELLED, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("prune", v1.OperationStatus_STATUS_SYSTEM_CANCELLED, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("check", v1.OperationStatus_STATUS_SYSTEM_CANCELLED, pastEnd.Add(-time.Minute), pastEnd),
				makeOp("forget", v1.OperationStatus_STATUS_SYSTEM_CANCELLED, pastEnd.Add(-time.Minute), pastEnd),
			},
		},
		{
			name: "incomplete_zero_end",
			ops: []*v1.Operation{
				makeOp("backup", v1.OperationStatus_STATUS_ERROR, pastEnd.Add(-time.Minute), time.Time{}),
				makeOp("prune", v1.OperationStatus_STATUS_ERROR, pastEnd.Add(-time.Minute), time.Time{}),
				makeOp("check", v1.OperationStatus_STATUS_ERROR, pastEnd.Add(-time.Minute), time.Time{}),
				makeOp("forget", v1.OperationStatus_STATUS_ERROR, pastEnd.Add(-time.Minute), time.Time{}),
			},
		},
	}

	schedKinds := []struct {
		name    string
		build   func(clock v1.Schedule_Clock) *v1.Schedule
		enabled bool
	}{
		{
			name:    "nil",
			build:   func(clock v1.Schedule_Clock) *v1.Schedule { return nil },
			enabled: false,
		},
		{
			name: "disabled",
			build: func(clock v1.Schedule_Clock) *v1.Schedule {
				return &v1.Schedule{
					Clock:    clock,
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				}
			},
			enabled: false,
		},
		{
			name: "max_hours_6",
			build: func(clock v1.Schedule_Clock) *v1.Schedule {
				return &v1.Schedule{
					Clock:    clock,
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 6},
				}
			},
			enabled: true,
		},
		{
			name: "max_days_7",
			build: func(clock v1.Schedule_Clock) *v1.Schedule {
				return &v1.Schedule{
					Clock:    clock,
					Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 7},
				}
			},
			enabled: true,
		},
		{
			name: "cron_monthly",
			build: func(clock v1.Schedule_Clock) *v1.Schedule {
				return &v1.Schedule{
					Clock:    clock,
					Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
				}
			},
			enabled: true,
		},
		{
			name: "cron_nth_weekday",
			build: func(clock v1.Schedule_Clock) *v1.Schedule {
				return &v1.Schedule{
					Clock:    clock,
					Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#1"},
				}
			},
			enabled: true,
		},
	}

	clocks := []v1.Schedule_Clock{
		v1.Schedule_CLOCK_DEFAULT,
		v1.Schedule_CLOCK_LOCAL,
		v1.Schedule_CLOCK_UTC,
		v1.Schedule_CLOCK_LAST_RUN_TIME,
	}

	taskKinds := []struct {
		name          string
		isMaintenance bool
		newTask       func(r *v1.Repo, p *v1.Plan) Task
	}{
		{
			name:          "backup",
			isMaintenance: false,
			newTask: func(r *v1.Repo, p *v1.Plan) Task {
				return NewScheduledBackupTask(r, p)
			},
		},
		{
			name:          "prune",
			isMaintenance: true,
			newTask: func(r *v1.Repo, _ *v1.Plan) Task {
				return NewPruneTask(r, PlanForSystemTasks, false)
			},
		},
		{
			name:          "check",
			isMaintenance: true,
			newTask: func(r *v1.Repo, _ *v1.Plan) Task {
				return NewCheckTask(r, PlanForSystemTasks, false)
			},
		},
		{
			name:          "scheduled_forget",
			isMaintenance: true,
			newTask: func(r *v1.Repo, _ *v1.Plan) Task {
				return NewScheduledForgetTask(r, PlanForSystemTasks, false)
			},
		},
	}

	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			opstore, err := sqlitestore.NewMemorySqliteStore(t)
			if err != nil {
				t.Fatalf("failed to create opstore: %v", err)
			}
			for _, op := range state.ops {
				if err := opstore.Add(proto.Clone(op).(*v1.Operation)); err != nil {
					t.Fatalf("failed to seed op: %v", err)
				}
			}
			log, err := oplog.NewOpLog(opstore)
			if err != nil {
				t.Fatalf("failed to create oplog: %v", err)
			}

			for _, sk := range schedKinds {
				for _, clock := range clocks {
					sched := sk.build(clock)
					repo := &v1.Repo{
						Id:   repoID,
						Guid: repoGUID,
						PrunePolicy: &v1.PrunePolicy{
							Schedule: proto.Clone(sched).(*v1.Schedule),
						},
						CheckPolicy: &v1.CheckPolicy{
							Schedule: proto.Clone(sched).(*v1.Schedule),
						},
						ForgetPolicy: &v1.ForgetPolicy{
							Schedule: proto.Clone(sched).(*v1.Schedule),
							Retention: &v1.RetentionPolicy{
								Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
							},
						},
					}
					plan := &v1.Plan{
						Id:       planID,
						Repo:     repoID,
						Schedule: proto.Clone(sched).(*v1.Schedule),
					}
					cfg := &v1.Config{
						Instance: instanceID,
						Repos:    []*v1.Repo{repo},
						Plans:    []*v1.Plan{plan},
					}
					runner := newTestTaskRunner(t, cfg, log)

					for _, tk := range taskKinds {
						cellName := tk.name + "/" + sk.name + "/" + clock.String()
						task := tk.newTask(repo, plan)

						st, err := task.Next(now, runner)
						if err != nil {
							t.Fatalf("%s: Next returned error: %v", cellName, err)
						}

						if !sk.enabled {
							if !st.Eq(NeverScheduledTask) {
								t.Fatalf("%s: disabled schedule returned %+v, want NeverScheduledTask", cellName, st)
							}
							continue
						}

						if st.Eq(NeverScheduledTask) {
							t.Fatalf("%s: enabled schedule returned NeverScheduledTask", cellName)
						}
						if st.RunAt.IsZero() {
							t.Fatalf("%s: RunAt is zero", cellName)
						}
						if st.RunAt.Year() < 2000 || st.RunAt.Year() > 2100 {
							t.Fatalf("%s: RunAt year %d out of bounds (%v)", cellName, st.RunAt.Year(), st.RunAt)
						}
						if st.Op == nil {
							t.Fatalf("%s: ScheduledTask.Op is nil", cellName)
						}

						op := proto.Clone(st.Op).(*v1.Operation)
						op.Id = 1
						op.Modno = 1
						op.FlowId = 1
						op.InstanceId = cfg.Instance
						op.PlanId = task.PlanID()
						op.RepoId = repo.Id
						op.RepoGuid = repo.Guid
						op.Status = v1.OperationStatus_STATUS_PENDING
						op.UnixTimeStartMs = st.RunAt.UnixMilli()
						if err := protoutil.ValidateOperation(op); err != nil {
							t.Fatalf("%s: ValidateOperation failed: %v", cellName, err)
						}

						if clock != v1.Schedule_CLOCK_LAST_RUN_TIME {
							if !st.RunAt.After(now) {
								t.Errorf("%s: RunAt %v should be after now %v", cellName, st.RunAt, now)
							}
							continue
						}

						if tk.isMaintenance {
							switch state.name {
							case "backup_only", "incomplete_zero_end":
								if !st.RunAt.Equal(now) {
									t.Errorf("%s: RunAt %v, want now %v", cellName, st.RunAt, now)
								}
							case "empty", "maintenance_only", "backup_then_maintenance":
								if !st.RunAt.After(now) {
									t.Errorf("%s: RunAt %v should be after now %v", cellName, st.RunAt, now)
								}
							case "maintenance_then_backup":
								if !st.RunAt.After(olderEnd) {
									t.Errorf("%s: RunAt %v should be after olderEnd %v", cellName, st.RunAt, olderEnd)
								}
							}
						}
					}
				}
			}
		})
	}
}

func TestStatsTaskNextRecoversAfterTransientQueryError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	repo := &v1.Repo{
		Id:   "repo1",
		Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
	}
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo},
	}

	opstore, err := sqlitestore.NewMemorySqliteStore(t)
	if err != nil {
		t.Fatalf("NewMemorySqliteStore: %v", err)
	}
	log, err := oplog.NewOpLog(opstore)
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	runner := newTestTaskRunner(t, cfg, log)

	task := NewStatsTask(repo, PlanForSystemTasks, false)

	// First call hits a transient oplog query error.
	runner.queryOpsErr = errors.New("transient sqlite busy")
	if _, err := task.Next(now, runner); err == nil {
		t.Fatal("expected error from StatsTask.Next on transient query failure")
	}

	// Second call after error clears schedules the stats task.
	runner.queryOpsErr = nil
	st, err := task.Next(now, runner)
	if err != nil {
		t.Fatalf("StatsTask.Next after recovery: %v", err)
	}
	if _, ok := st.Op.GetOp().(*v1.Operation_OperationStats); !st.RunAt.Equal(now) || !ok {
		t.Fatalf("unexpected ScheduledTask after recovery: %+v", st)
	}

	// Recording the completed stats op suppresses runs within 24h, then allows
	// scheduling again once 24h have elapsed.
	if err := runner.CreateOperation(&v1.Operation{
		InstanceId:      "inst1",
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          PlanForSystemTasks,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.UnixMilli(),
		UnixTimeEndMs:   now.UnixMilli(),
		Op:              &v1.Operation_OperationStats{},
	}); err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}

	within24h, err := task.Next(now.Add(12*time.Hour), runner)
	if err != nil {
		t.Fatalf("StatsTask.Next within 24h: %v", err)
	}
	if !within24h.Eq(NeverScheduledTask) {
		t.Fatalf("expected NeverScheduledTask within 24h, got %+v", within24h)
	}

	after48h := now.Add(48 * time.Hour)
	st2, err := task.Next(after48h, runner)
	if err != nil {
		t.Fatalf("StatsTask.Next after 48h: %v", err)
	}
	if _, ok := st2.Op.GetOp().(*v1.Operation_OperationStats); !st2.RunAt.Equal(after48h) || !ok {
		t.Fatalf("expected stats task after 48h, got %+v", st2)
	}
}

func TestScheduledForgetIgnoresPlanAndRemoteForgets(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	repo := &v1.Repo{Id: "repo1", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits), ForgetPolicy: &v1.ForgetPolicy{Schedule: &v1.Schedule{Clock: v1.Schedule_CLOCK_LAST_RUN_TIME, Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 4}}}}
	runner := setupTestRunner(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo}}, &fakeRepoOrchestrator{})
	add := func(inst, plan string, at time.Time, op *v1.Operation) {
		op.InstanceId, op.RepoId, op.RepoGuid, op.PlanId, op.Status, op.UnixTimeStartMs, op.UnixTimeEndMs = inst, repo.Id, repo.Guid, plan, v1.OperationStatus_STATUS_SUCCESS, at.Add(-time.Minute).UnixMilli(), at.UnixMilli()
		_ = runner.CreateOperation(op)
	}
	oldForget := now.Add(-3 * time.Hour)
	add("inst1", PlanForSystemTasks, oldForget, &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}})
	add("inst1", "plan1", now.Add(-2*time.Hour), &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}})
	add("inst1", "plan1", now.Add(-30*time.Minute), &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}})
	add("other-inst", PlanForSystemTasks, now.Add(-15*time.Minute), &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}})
	if st, err := NewScheduledForgetTask(repo, PlanForSystemTasks, false).Next(now, runner); err != nil || !st.RunAt.Equal(oldForget.Add(4*time.Hour)) {
		t.Fatalf("Next = (%v, %v), want %v", st.RunAt, err, oldForget.Add(4*time.Hour))
	}
}
