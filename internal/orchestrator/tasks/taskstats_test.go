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

func TestStatsTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "success",
			fake: &fakeRepoOrchestrator{
				statsResult: &v1.RepoStats{
					TotalSize: 1000,
				},
			},
		},
		{
			name:    "stats error",
			fake:    &fakeRepoOrchestrator{statsErr: fmt.Errorf("stats failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffStatsTask(repo, time.Now())
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				statsOp := st.Op.GetOperationStats()
				require.NotNil(t, statsOp)
				assert.Equal(t, tc.fake.statsResult.TotalSize, statsOp.Stats.TotalSize)
			}
		})
	}
}
