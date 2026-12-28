package tasks

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnlockTaskGivesUpOnUnresponsiveRepo(t *testing.T) {
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	runner := setupTestRunner(t, newTestConfig(repo, &v1.Plan{Id: "plan1", Repo: "repo1"}), &fakeRepoOrchestrator{
		onUnlock: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		task := NewOneoffUnlockTask(repo, start)
		st, err := task.Next(start, runner)
		require.NoError(t, err)
		st.Task = task

		require.ErrorIs(t, task.Run(t.Context(), st, runner), context.DeadlineExceeded)
		assert.Equal(t, unlockTimeout, time.Since(start))
	})
}
