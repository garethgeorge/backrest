package tasks

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestTaskConstructorScopes(t *testing.T) {
	t.Parallel()
	repo := &v1.Repo{Id: "repo1"}
	plan := &v1.Plan{Id: "plan1", Repo: repo.Id}
	now := time.Now()

	cases := []struct {
		name string
		task Task
		want v1.Hook_Scope
	}{
		{"scheduled backup", NewScheduledBackupTask(repo, plan), v1.Hook_SCOPE_TASK_BACKUP},
		{"oneoff backup", NewOneoffBackupTask(repo, plan, now, false), v1.Hook_SCOPE_TASK_BACKUP},
		{"oneoff forget", NewOneoffForgetTask(repo, plan.Id, 0, now), v1.Hook_SCOPE_TASK_FORGET},
		{"scheduled forget", NewScheduledForgetTask(repo, PlanForSystemTasks, false), v1.Hook_SCOPE_TASK_FORGET},
		{"prune", NewPruneTask(repo, PlanForSystemTasks, false), v1.Hook_SCOPE_TASK_PRUNE},
		{"check", NewCheckTask(repo, PlanForSystemTasks, false), v1.Hook_SCOPE_TASK_CHECK},
		{"restore", NewOneoffRestoreTask(repo, plan.Id, 0, now, "snap", "/", "/tmp"), v1.Hook_SCOPE_TASK_RESTORE},
		{"forget snapshot", NewOneoffForgetSnapshotTask(repo, plan.Id, 0, now, "snap"), v1.Hook_SCOPE_TASK},
		{"index snapshots", NewOneoffIndexSnapshotsTask(repo, now), v1.Hook_SCOPE_TASK},
		{"stats", NewStatsTask(repo, PlanForSystemTasks, false), v1.Hook_SCOPE_TASK},
		{"unlock", NewOneoffUnlockTask(repo, now), v1.Hook_SCOPE_TASK},
		{"oneoff initialize", NewOneoffInitializeTask(repo, now), v1.Hook_SCOPE_TASK},
		{"pending initialize", NewPendingInitializeTask(repo, false, time.Second, time.Minute, nil), v1.Hook_SCOPE_TASK},
		{"run command", NewOneoffRunCommandTask(repo, PlanForSystemTasks, 0, now, "version"), v1.Hook_SCOPE_TASK},
		{"collect garbage", NewCollectGarbageTask(nil), v1.Hook_SCOPE_UNSPECIFIED},
	}

	for _, tc := range cases {
		if got := tc.task.Scope(); got != tc.want {
			t.Errorf("%s: Scope() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
