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

func TestPruneTaskRun(t *testing.T) {
	tests := []struct {
		name          string
		fake          *fakeRepoOrchestrator
		wantErr       bool
		wantHooks     []v1.Hook_Condition
		wantScheduled int
		scheduledType string
	}{
		{
			name:          "success",
			fake:          &fakeRepoOrchestrator{},
			wantHooks:     []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_START, v1.Hook_CONDITION_PRUNE_SUCCESS},
			wantScheduled: 1,
			scheduledType: "stats",
		},
		{
			name:      "prune error",
			fake:      &fakeRepoOrchestrator{pruneErr: fmt.Errorf("prune failed")},
			wantErr:   true,
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_START, v1.Hook_CONDITION_PRUNE_ERROR, v1.Hook_CONDITION_ANY_ERROR},
		},
		{
			name:      "unlock error",
			fake:      &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			wantErr:   true,
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_ERROR, v1.Hook_CONDITION_ANY_ERROR},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffPruneTask(repo, time.Now())
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			for _, cond := range tc.wantHooks {
				assert.True(t, hookContains(runner.hookCalls, cond), "expected hook %v", cond)
			}

			assert.Len(t, runner.scheduledTasks, tc.wantScheduled)
			if tc.scheduledType != "" && len(runner.scheduledTasks) > 0 {
				assert.Equal(t, tc.scheduledType, runner.scheduledTasks[0].Task.Type())
			}
		})
	}
}
