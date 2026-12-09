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

func TestCheckTaskRun(t *testing.T) {
	tests := []struct {
		name      string
		fake      *fakeRepoOrchestrator
		wantErr   bool
		wantHooks []v1.Hook_Condition
	}{
		{
			name:      "success",
			fake:      &fakeRepoOrchestrator{},
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START, v1.Hook_CONDITION_CHECK_SUCCESS},
		},
		{
			name:      "check error",
			fake:      &fakeRepoOrchestrator{checkErr: fmt.Errorf("check failed")},
			wantErr:   true,
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START, v1.Hook_CONDITION_CHECK_ERROR, v1.Hook_CONDITION_ANY_ERROR},
		},
		{
			name:      "unlock error",
			fake:      &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			wantErr:   true,
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_ERROR, v1.Hook_CONDITION_ANY_ERROR},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffCheckTask(repo, time.Now())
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
		})
	}
}
