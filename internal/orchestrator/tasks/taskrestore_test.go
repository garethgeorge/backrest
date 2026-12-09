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

func TestRestoreTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "success",
			fake: &fakeRepoOrchestrator{
				restoreResult: &v1.RestoreProgressEntry{
					MessageType:   "summary",
					TotalFiles:    10,
					TotalBytes:    5000,
					FilesRestored: 10,
					BytesRestored: 5000,
				},
			},
		},
		{
			name:    "restore error",
			fake:    &fakeRepoOrchestrator{restoreErr: fmt.Errorf("restore failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffRestoreTask(repo, "plan1", 1, time.Now(), testSnapshotID, "/data", "/tmp/restore")
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				restoreOp := st.Op.GetOperationRestore()
				require.NotNil(t, restoreOp)
				assert.NotNil(t, restoreOp.LastStatus)
			}
		})
	}
}
