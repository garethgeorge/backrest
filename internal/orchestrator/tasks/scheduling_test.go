package tasks

import (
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
		task     RecurringTask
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
			task: NewScheduledCheckTask(repoAbsolute, "_system_"),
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
			task: NewScheduledCheckTask(repoRelative, "_system_"),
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
			task: NewScheduledCheckTask(repoRelative, "_system_"),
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
			task: NewScheduledPruneTask(repoAbsolute, "_system_"),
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
			task: NewScheduledPruneTask(repoRelative, "_system_"),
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
			task: NewScheduledPruneTask(repoRelative, "_system_"),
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
			task: NewScheduledPruneTask(repoRelativeCron, "_system_"),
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
			task: NewScheduledCheckTask(repoRelativeCron, "_system_"),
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
			task: NewScheduledForgetTask(repoRelativeCron, "_system_"),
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
			task:     NewScheduledPruneTask(repoRelativeCron, "_system_"),
			ops:      nil,
			wantTime: mustParseTime(t, "1970-02-01T00:00:00-08:00"),
		},
		{
			name: "prune schedule relative interval with backup and no prior prune",
			task: NewScheduledPruneTask(repoRelative, "_system_"),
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

			runAt, err := tc.task.NextRun(now, runner)
			if err != nil {
				t.Fatalf("failed to get next task: %v", err)
			}

			if !runAt.Equal(tc.wantTime) {
				t.Errorf("got run at %v, want %v", runAt.Format(time.RFC3339), tc.wantTime.Format(time.RFC3339))
			}
		})
	}
}

func TestScheduledBackupTaskNextRun(t *testing.T) {
	t.Parallel()

	now := time.Date(2020, 3, 10, 10, 15, 0, 0, time.UTC)

	t.Run("no prior backup uses now instead of wall clock and obeys PlanPausedUntil", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)}
		plan := &v1.Plan{
			Id:   "plan-interval",
			Repo: repo.Id,
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 2},
			},
		}
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo},
			Plans:    []*v1.Plan{plan},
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
		task := NewScheduledBackupTask(repo, plan)

		runAt, err := task.NextRun(now, runner)
		if err != nil {
			t.Fatalf("NextRun: %v", err)
		}
		want := now.Add(2 * time.Hour)
		if !runAt.Equal(want) {
			t.Fatalf("got runAt %v, want %v (derived from passed-in now, not wall clock)", runAt, want)
		}

		pausedUntil := now.Add(5 * time.Hour)
		runner.planPausedUntil = map[string]time.Time{plan.Id: pausedUntil}
		runAt, err = task.NextRun(now, runner)
		if err != nil {
			t.Fatalf("NextRun while paused: %v", err)
		}
		if !runAt.Equal(pausedUntil) {
			t.Fatalf("got runAt %v while paused, want %v", runAt, pausedUntil)
		}
	})

	t.Run("cron obeys PlanPausedUntil differently for wall-clock vs last-run clock", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)}
		planDefaultClock := &v1.Plan{
			Id:   "cron-default",
			Repo: repo.Id,
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
				Clock:    v1.Schedule_CLOCK_DEFAULT,
			},
		}
		planLastRunClock := &v1.Plan{
			Id:   "cron-last-run",
			Repo: repo.Id,
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
				Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
			},
		}
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo},
			Plans:    []*v1.Plan{planDefaultClock, planLastRunClock},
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
		pausedUntil := time.Date(2020, 3, 10, 12, 30, 0, 0, time.UTC)
		runner.planPausedUntil = map[string]time.Time{
			planDefaultClock.Id: pausedUntil,
			planLastRunClock.Id: pausedUntil,
		}

		// CLOCK_DEFAULT skips to the next cron tick after pausedUntil (13:00).
		gotDefault, err := NewScheduledBackupTask(repo, planDefaultClock).NextRun(now, runner)
		if err != nil {
			t.Fatalf("NextRun(default clock): %v", err)
		}
		wantDefault := time.Date(2020, 3, 10, 13, 0, 0, 0, time.UTC)
		if !gotDefault.Equal(wantDefault) {
			t.Fatalf("default clock paused runAt = %v, want %v", gotDefault, wantDefault)
		}

		// CLOCK_LAST_RUN_TIME runs immediately at pausedUntil when the missed tick became due.
		gotLastRun, err := NewScheduledBackupTask(repo, planLastRunClock).NextRun(now, runner)
		if err != nil {
			t.Fatalf("NextRun(last run clock): %v", err)
		}
		if !gotLastRun.Equal(pausedUntil) {
			t.Fatalf("last-run clock paused runAt = %v, want %v", gotLastRun, pausedUntil)
		}
	})
}

func TestRateLimitedStatsTaskNextRun(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)}
	cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo}}

	now := time.Date(2020, 6, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		lastEnd  time.Time
		wantZero bool
	}{
		{
			name:     "no prior stats runs now",
			wantZero: false,
		},
		{
			name:     "prior stats 12h ago relative to passed now is skipped",
			lastEnd:  now.Add(-12 * time.Hour),
			wantZero: true,
		},
		{
			name:     "prior stats 24h ago relative to passed now runs",
			lastEnd:  now.Add(-24 * time.Hour),
			wantZero: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opstore, err := sqlitestore.NewMemorySqliteStore(t)
			if err != nil {
				t.Fatalf("NewMemorySqliteStore: %v", err)
			}
			if !tc.lastEnd.IsZero() {
				if err := opstore.Add(&v1.Operation{
					InstanceId:      "inst1",
					RepoId:          repo.Id,
					RepoGuid:        repo.Guid,
					PlanId:          PlanForSystemTasks,
					UnixTimeStartMs: tc.lastEnd.Add(-time.Minute).UnixMilli(),
					UnixTimeEndMs:   tc.lastEnd.UnixMilli(),
					Status:          v1.OperationStatus_STATUS_SUCCESS,
					Op:              &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{}},
				}); err != nil {
					t.Fatalf("opstore.Add: %v", err)
				}
			}
			log, err := oplog.NewOpLog(opstore)
			if err != nil {
				t.Fatalf("NewOpLog: %v", err)
			}
			runner := newTestTaskRunner(t, cfg, log)
			task := NewRateLimitedStatsTask(repo, PlanForSystemTasks)

			runAt, err := task.NextRun(now, runner)
			if err != nil {
				t.Fatalf("NextRun: %v", err)
			}
			if tc.wantZero && !runAt.IsZero() {
				t.Fatalf("expected zero runAt, got %v", runAt)
			}
			if !tc.wantZero && !runAt.Equal(now) {
				t.Fatalf("expected runAt %v, got %v", now, runAt)
			}
		})
	}

	t.Run("after Run returns zero without rescheduling", func(t *testing.T) {
		t.Parallel()

		opstore, err := sqlitestore.NewMemorySqliteStore(t)
		if err != nil {
			t.Fatalf("NewMemorySqliteStore: %v", err)
		}
		log, err := oplog.NewOpLog(opstore)
		if err != nil {
			t.Fatalf("NewOpLog: %v", err)
		}
		runner := newTestTaskRunner(t, cfg, log)
		runner.orchestrator = &fakeRepoOrchestrator{}
		task := NewRateLimitedStatsTask(repo, PlanForSystemTasks)

		op := task.NewOperation()
		if err := task.Run(t.Context(), op, runner); err != nil {
			t.Fatalf("Run: %v", err)
		}

		// Even without writing the completed op back into oplog, NextRun returns zero.
		nextAt, err := task.NextRun(now.Add(48*time.Hour), runner)
		if err != nil {
			t.Fatalf("NextRun after Run: %v", err)
		}
		if !nextAt.IsZero() {
			t.Fatalf("expected zero runAt after Run, got %v", nextAt)
		}
	})
}

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("failed to parse time: %v", err)
	}
	return tm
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
