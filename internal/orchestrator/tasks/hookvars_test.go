package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHookVarsEventName(t *testing.T) {
	// for every value of condition, check that the event name is correct
	values := v1.Hook_Condition(0).Descriptor().Values()
	for i := 0; i < values.Len(); i++ {
		condition := v1.Hook_Condition(values.Get(i).Number())
		if condition == v1.Hook_CONDITION_UNKNOWN {
			continue
		}

		vars := HookVars{}
		if vars.EventName(condition) == "unknown" {
			t.Errorf("unexpected event name for condition %v", condition)
		}
	}
}

func TestBackupTaskHookVarsTrigger(t *testing.T) {
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	plan := &v1.Plan{
		Id:   "plan1",
		Repo: "repo1",
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1},
		},
	}

	tests := []struct {
		name        string
		task        func() *BackupTask
		backupErr   error
		wantTrigger string
	}{
		{
			name:        "scheduled backup",
			task:        func() *BackupTask { return NewScheduledBackupTask(repo, plan) },
			wantTrigger: TriggerScheduled,
		},
		{
			name:        "manual (one-off) backup",
			task:        func() *BackupTask { return NewOneoffBackupTask(repo, plan, time.Now(), false) },
			wantTrigger: TriggerManual,
		},
		{
			name:        "scheduled backup error",
			task:        func() *BackupTask { return NewScheduledBackupTask(repo, plan) },
			backupErr:   fmt.Errorf("backup failed"),
			wantTrigger: TriggerScheduled,
		},
		{
			name:        "manual (one-off) backup error",
			task:        func() *BackupTask { return NewOneoffBackupTask(repo, plan, time.Now(), false) },
			backupErr:   fmt.Errorf("backup failed"),
			wantTrigger: TriggerManual,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType: "summary",
					SnapshotId:  testSnapshotID,
				},
				backupErr: tc.backupErr,
			}
			runner := setupTestRunner(t, newTestConfig(repo, plan), fake)

			task := tc.task()
			st := nextAndCreate(t, task, runner)
			err := task.Run(context.Background(), st, runner)
			if tc.backupErr != nil {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			// The snapshot start hook matters most here: it is where a hook can
			// decide to skip a scheduled run while letting manual runs through.
			require.True(t, hookContains(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_START), "expected snapshot start hook")
			for _, call := range runner.hookCalls {
				assert.Equal(t, tc.wantTrigger, call.Vars.Trigger, "hook conditions %v", call.Events)
			}
		})
	}
}

func TestHookVarsTriggerTemplate(t *testing.T) {
	got, err := HookVars{Trigger: TriggerManual}.renderTemplate(`{{ if eq .Trigger "manual" }}skip checks{{ else }}run checks{{ end }}`)
	require.NoError(t, err)
	assert.Equal(t, "skip checks", got)
}
