package tasks

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackupTaskScopeAndOutcomeReporting(t *testing.T) {
	t.Parallel()

	t.Run("asserts SCOPE_TASK_BACKUP and aborts when scope missing", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		runner := setupTestRunner(t, newTestConfig(repo, plan), &fakeRepoOrchestrator{})
		runner.assertInScopeErr = errors.New("scope missing")

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)
		err := task.Run(context.Background(), st, runner)
		require.ErrorContains(t, err, "scope missing")
		assert.Equal(t, []v1.Hook_Scope{v1.Hook_SCOPE_TASK_BACKUP}, runner.assertedScopes)
	})

	t.Run("reports non-nil SnapshotStats on early errors", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name          string
			setup         func(*testTaskRunner, *fakeRepoOrchestrator)
			omitPlan      bool
			wantErrSubstr string
		}{
			{
				name:          "missing repo orchestrator",
				setup:         func(r *testTaskRunner, _ *fakeRepoOrchestrator) { r.orchestrator = nil },
				wantErrSubstr: "no repo orchestrator configured",
			},
			{
				name:          "missing plan",
				omitPlan:      true,
				wantErrSubstr: "plan not found",
			},
			{
				name:          "auto unlock error",
				setup:         func(_ *testTaskRunner, f *fakeRepoOrchestrator) { f.unlockErr = errors.New("403 Forbidden") },
				wantErrSubstr: "403 Forbidden",
			},
			{
				name: "missing final summary progress entry",
				setup: func(_ *testTaskRunner, f *fakeRepoOrchestrator) {
					f.backupResult = &restic.BackupProgressEntry{MessageType: "", SnapshotId: testSnapshotID}
				},
				wantErrSubstr: "expected a final backup progress entry",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
				plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
				cfg := newTestConfig(repo, plan)
				if tc.omitPlan {
					cfg = newTestConfig(repo)
				}
				fake := &fakeRepoOrchestrator{}
				runner := setupTestRunner(t, cfg, fake)
				if tc.setup != nil {
					tc.setup(runner, fake)
				}
				task := NewOneoffBackupTask(repo, plan, time.Now(), false)
				st := nextAndCreate(t, task, runner)
				err := task.Run(context.Background(), st, runner)
				require.ErrorContains(t, err, tc.wantErrSubstr)
				_, hv := runner.mergedOutcome()
				assert.NotNil(t, hv.SnapshotStats)
			})
		}
	})

	t.Run("AddFlowStep errors preserve backup success and partial backup warning", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{
			Id:   "plan1",
			Repo: "repo1",
			Retention: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1},
			},
		}
		fake := &fakeRepoOrchestrator{
			backupResult: &restic.BackupProgressEntry{MessageType: "summary", SnapshotId: testSnapshotID},
		}
		runner := setupTestRunner(t, newTestConfig(repo, plan), fake)
		runner.addFlowStepErr = errors.New("flow closed")

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))
		res, hv := runner.mergedOutcome()
		assert.Equal(t, ScopeStatusSuccess, res.Status)
		assert.Equal(t, testSnapshotID, hv.SnapshotId)

		// Partial backup keeps WARNING status even when AddFlowStep fails.
		fake2 := &fakeRepoOrchestrator{
			backupErr:    restic.ErrPartialBackup,
			backupResult: &restic.BackupProgressEntry{MessageType: "summary", SnapshotId: testSnapshotID},
		}
		runner2 := setupTestRunner(t, newTestConfig(repo, plan), fake2)
		runner2.addFlowStepErr = errors.New("flow closed")
		task2 := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st2 := nextAndCreate(t, task2, runner2)
		require.NoError(t, task2.Run(context.Background(), st2, runner2))
		assert.Equal(t, v1.OperationStatus_STATUS_WARNING, st2.Op.Status)
		res2, _ := runner2.mergedOutcome()
		assert.Equal(t, ScopeStatusWarning, res2.Status)
		assert.Contains(t, res2.Warning, "partial backup")
	})
}

func TestClassifyScopeErrorAndPostCompletionHookError(t *testing.T) {
	t.Parallel()

	t.Run("ClassifyScopeError distinguishes cancel from deadline", func(t *testing.T) {
		cancelledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.Equal(t, ScopeStatusCancelled, ClassifyScopeError(cancelledCtx, errors.New("killed")))
		assert.Equal(t, ScopeStatusCancelled, ClassifyScopeError(context.Background(), TaskCancelledError{}))

		deadlineCtx, deadlineCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer deadlineCancel()
		assert.Equal(t, ScopeStatusError, ClassifyScopeError(deadlineCtx, context.DeadlineExceeded))

		retryErr := &TaskRetryError{Err: errors.New("tmp"), Backoff: func(int) time.Duration { return time.Minute }}
		assert.Equal(t, ScopeStatusRetrying, ClassifyScopeError(context.Background(), retryErr))
		assert.Equal(t, ScopeStatusError, ClassifyScopeError(context.Background(), errors.New("boom")))
		assert.Equal(t, ScopeStatusUnset, ClassifyScopeError(context.Background(), nil))
	})

	t.Run("ScopeStatus lattice merge order", func(t *testing.T) {
		assert.Equal(t, ScopeStatusSuccess, ScopeStatusUnset.Resolve())
		assert.Equal(t, ScopeStatusSkipped, ScopeStatusUnset.Merge(ScopeStatusSkipped))
		assert.Equal(t, ScopeStatusSuccess, ScopeStatusSkipped.Merge(ScopeStatusSuccess))
		assert.Equal(t, ScopeStatusWarning, ScopeStatusSuccess.Merge(ScopeStatusWarning))
		assert.Equal(t, ScopeStatusRetrying, ScopeStatusWarning.Merge(ScopeStatusRetrying))
		assert.Equal(t, ScopeStatusCancelled, ScopeStatusRetrying.Merge(ScopeStatusCancelled))
		assert.Equal(t, ScopeStatusError, ScopeStatusCancelled.Merge(ScopeStatusError))
	})

	t.Run("PostCompletionHookError strips TaskRetryError", func(t *testing.T) {
		underlying := errors.New("webhook 500")
		err := PostCompletionHookError(nil, "exit hook", fmt.Errorf("wrap: %w", &TaskRetryError{
			Err:     underlying,
			Backoff: func(int) time.Duration { return time.Minute },
		}))
		require.Error(t, err)
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr))
		assert.ErrorIs(t, err, underlying)
	})
}
