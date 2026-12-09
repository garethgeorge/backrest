package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForgetSnapshotTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "success",
			fake: &fakeRepoOrchestrator{},
		},
		{
			name:    "forget snapshot error",
			fake:    &fakeRepoOrchestrator{forgetSnapshotErr: fmt.Errorf("forget failed")},
			wantErr: true,
		},
		{
			name:    "unlock error",
			fake:    &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffForgetSnapshotTask(repo, "plan1", 1, time.Now(), testSnapshotID)
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				// On success, the task schedules an index snapshots task
				require.Len(t, runner.scheduledTasks, 1)
				assert.Equal(t, "index_snapshots", runner.scheduledTasks[0].Task.Type())
			}
		})
	}
}
