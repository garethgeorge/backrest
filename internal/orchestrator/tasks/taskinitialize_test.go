package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExponentialBackoff(t *testing.T) {
	t.Parallel()

	t.Run("defaults 15s to 15m", func(t *testing.T) {
		t.Parallel()
		fn := exponentialBackoff(0, 0)
		assert.Equal(t, 15*time.Second, fn(0))
		assert.Equal(t, 15*time.Second, fn(1))
		assert.Equal(t, 30*time.Second, fn(2))
		assert.Equal(t, 60*time.Second, fn(3))
		assert.Equal(t, 120*time.Second, fn(4))
		assert.Equal(t, 240*time.Second, fn(5))
		assert.Equal(t, 480*time.Second, fn(6))
		assert.Equal(t, 15*time.Minute, fn(7))
		assert.Equal(t, 15*time.Minute, fn(8))
	})

	t.Run("shift overflow safety for large attempts", func(t *testing.T) {
		t.Parallel()
		fn := exponentialBackoff(15*time.Second, 15*time.Minute)
		assert.Equal(t, 15*time.Minute, fn(64))
		assert.Equal(t, 15*time.Minute, fn(1000))
		assert.Equal(t, 15*time.Minute, fn(1<<30))

		bigMax := time.Duration(math.MaxInt64)
		fnBig := exponentialBackoff(time.Second, bigMax)
		assert.Equal(t, bigMax, fnBig(100))
		assert.Equal(t, bigMax, fnBig(100000))
	})

	t.Run("odd maxBackoff does not clamp early", func(t *testing.T) {
		t.Parallel()
		fn := exponentialBackoff(2*time.Nanosecond, 5*time.Nanosecond)
		assert.Equal(t, 2*time.Nanosecond, fn(1))
		assert.Equal(t, 4*time.Nanosecond, fn(2))
		assert.Equal(t, 5*time.Nanosecond, fn(3))
	})

	t.Run("max less than initial clamps to initial", func(t *testing.T) {
		t.Parallel()
		fn := exponentialBackoff(10*time.Second, 2*time.Second)
		assert.Equal(t, 10*time.Second, fn(1))
		assert.Equal(t, 10*time.Second, fn(5))
	})
}

func TestPendingInitializeTaskNextIsStateless(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "pending-repo", Uri: "/tmp/pending"}
	runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{})
	now := time.Now().Truncate(time.Millisecond)

	task := NewPendingInitializeTask(repo, false, 10*time.Millisecond, 100*time.Millisecond)
	assert.Equal(t, TaskTypeInitialize, task.Type())
	assert.Equal(t, PlanForSystemTasks, task.PlanID())
	assert.Equal(t, "pending-repo", task.RepoID())

	// Mutating caller's repo proto must not mutate task's cloned Repo().
	repo.Uri = "/tmp/mutated"
	assert.Equal(t, "/tmp/pending", task.Repo().GetUri())

	st, err := task.Next(now, runner)
	require.NoError(t, err)
	assert.True(t, st.RunAt.Equal(now))
	require.NotNil(t, st.Op)
	require.NotNil(t, st.Op.GetOperationInitialize())
	assert.Equal(t, "/tmp/pending", st.Op.GetOperationInitialize().GetRepositoryUri())

	now2 := now.Add(time.Second)
	st2, err := task.Next(now2, runner)
	require.NoError(t, err)
	assert.True(t, st2.RunAt.Equal(now2))
	require.NotNil(t, st2.Op)
	assert.Equal(t, "/tmp/pending", st2.Op.GetOperationInitialize().GetRepositoryUri())
}

func TestPendingInitializeTaskRun(t *testing.T) {
	t.Parallel()

	const discoveredGUID = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

	t.Run("Exists succeeds discovers GUID without calling Init and schedules snapshot index when newly initialized", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/existing"}
		fake := &fakeRepoOrchestrator{repoGUID: discoveredGUID}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		var resolvedID, resolvedURI, resolvedGUID string
		var resolvedCalls int
		runner.commitRepoGUIDFn = func(repoID, uri, guid string) (*v1.Repo, bool, error) {
			resolvedCalls++
			resolvedID, resolvedURI, resolvedGUID = repoID, uri, guid
			return &v1.Repo{Id: repoID, Uri: uri, Guid: guid}, true, nil
		}
		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, 1, fake.existsCalls)
		assert.Equal(t, 0, fake.initCalls)
		assert.Equal(t, 1, resolvedCalls)
		assert.Equal(t, "repo1", resolvedID)
		assert.Equal(t, "/srv/existing", resolvedURI)
		assert.Equal(t, discoveredGUID, resolvedGUID)
		assert.Equal(t, discoveredGUID, st.Op.RepoGuid)
		assert.Equal(t, "", st.Op.DisplayMessage)
		assert.Equal(t, v1.OperationInitialize_ACTION_CONNECTED_EXISTING, st.Op.GetOperationInitialize().GetAction())
		assert.Equal(t, discoveredGUID, st.Op.GetOperationInitialize().GetRepositoryId())
		assert.Equal(t, "/srv/existing", st.Op.GetOperationInitialize().GetRepositoryUri())
		assert.Equal(t, int32(0), st.Op.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetErrorMessage())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetOutputLogref())
		require.Len(t, runner.scheduledTasks, 1)
		assert.Equal(t, TaskTypeIndexSnapshots, runner.scheduledTasks[0].Task.Type())
		assert.Equal(t, "repo1", runner.scheduledTasks[0].Task.RepoID())
		assert.Equal(t, discoveredGUID, runner.scheduledTasks[0].Task.Repo().GetGuid())
		assert.Equal(t, TaskPriorityInteractive+TaskPriorityIndexSnapshots, runner.scheduledTasks[0].Priority)

		stored, err := runner.GetOperation(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, discoveredGUID, stored.RepoGuid)
		assert.Equal(t, "", stored.DisplayMessage)
		assert.Equal(t, v1.OperationInitialize_ACTION_CONNECTED_EXISTING, stored.GetOperationInitialize().GetAction())
		assert.Equal(t, discoveredGUID, stored.GetOperationInitialize().GetRepositoryId())
		assert.Equal(t, "/srv/existing", stored.GetOperationInitialize().GetRepositoryUri())
		assert.Equal(t, int32(0), stored.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, "", stored.GetOperationInitialize().GetErrorMessage())
	})

	t.Run("legacy placeholder upgrade with newlyInitialized=false does not schedule snapshot index", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "legacy-repo", Guid: "placeholder-guid", Uri: "/srv/legacy"}
		fake := &fakeRepoOrchestrator{repoGUID: discoveredGUID}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		var resolvedCalls int
		runner.commitRepoGUIDFn = func(repoID, uri, guid string) (*v1.Repo, bool, error) {
			resolvedCalls++
			return &v1.Repo{Id: repoID, Uri: uri, Guid: guid}, false, nil
		}
		task := NewPendingInitializeTask(repo, false, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, 1, resolvedCalls)
		assert.Empty(t, runner.scheduledTasks)
	})

	t.Run("ScheduleTask failure for snapshot index does not fail already-committed initialization", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/existing"}
		fake := &fakeRepoOrchestrator{repoGUID: discoveredGUID}
		runner := setupTestRunner(t, newTestConfig(repo), fake)
		runner.scheduleTaskErr = errors.New("queue stopped")
		runner.commitRepoGUIDFn = func(repoID, uri, guid string) (*v1.Repo, bool, error) {
			return &v1.Repo{Id: repoID, Uri: uri, Guid: guid}, true, nil
		}

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, discoveredGUID, st.Op.RepoGuid)
	})

	t.Run("Exists succeeds with RepoGUID error returns TaskRetryError and skips hooks", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/existing"}
		fake := &fakeRepoOrchestrator{guidErr: errors.New("cat config failed")}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		var resolvedCalls int
		runner.commitRepoGUIDFn = func(string, string, string) (*v1.Repo, bool, error) {
			resolvedCalls++
			return nil, false, nil
		}
		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.Contains(t, retryErr.Err.Error(), "cat config failed")
		assert.Equal(t, 10*time.Millisecond, retryErr.Backoff(1))
		assert.Equal(t, 0, resolvedCalls)
		assert.Equal(t, "", st.Op.RepoGuid)
	})

	t.Run("Exists succeeds with empty RepoGUID returns TaskRetryError", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/existing"}
		fake := &fakeRepoOrchestrator{repoGUID: ""}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.Contains(t, retryErr.Err.Error(), "empty guid")
	})

	t.Run("CommitRepoGUID error returns TaskRetryError and reverts op RepoGuid", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/existing"}
		fake := &fakeRepoOrchestrator{repoGUID: discoveredGUID}
		runner := setupTestRunner(t, newTestConfig(repo), fake)
		runner.commitRepoGUIDFn = func(string, string, string) (*v1.Repo, bool, error) {
			return nil, false, errors.New("disk full")
		}

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.Contains(t, retryErr.Err.Error(), "disk full")
		assert.Equal(t, "", st.Op.RepoGuid)
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, st.Op.GetOperationInitialize().GetAction())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetRepositoryId())
		assert.Equal(t, "/srv/existing", st.Op.GetOperationInitialize().GetRepositoryUri())
		assert.Equal(t, int32(0), st.Op.GetOperationInitialize().GetErrorCode())
		assert.Contains(t, st.Op.GetOperationInitialize().GetErrorMessage(), "disk full")

		stored, getErr := runner.GetOperation(st.Op.Id)
		require.NoError(t, getErr)
		assert.Equal(t, "", stored.RepoGuid)
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, stored.GetOperationInitialize().GetAction())
		assert.Equal(t, "", stored.GetOperationInitialize().GetRepositoryId())
		assert.Contains(t, stored.GetOperationInitialize().GetErrorMessage(), "disk full")
	})

	t.Run("CommitRepoGUID TaskCancelledError reverts op RepoGuid without wrapping in TaskRetryError", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/existing"}
		fake := &fakeRepoOrchestrator{repoGUID: discoveredGUID}
		runner := setupTestRunner(t, newTestConfig(repo), fake)
		runner.commitRepoGUIDFn = func(string, string, string) (*v1.Repo, bool, error) {
			return nil, false, fmt.Errorf("%w: repo changed during init", TaskCancelledError{})
		}

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		require.ErrorIs(t, err, TaskCancelledError{})
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr), "TaskCancelledError must not be wrapped in TaskRetryError")
		assert.Equal(t, "", st.Op.RepoGuid)
		assert.Equal(t, "", st.Op.DisplayMessage)
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, st.Op.GetOperationInitialize().GetAction())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetRepositoryId())
		assert.Equal(t, int32(0), st.Op.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetErrorMessage())

		stored, getErr := runner.GetOperation(st.Op.Id)
		require.NoError(t, getErr)
		assert.Equal(t, "", stored.RepoGuid)
		assert.Equal(t, "", stored.DisplayMessage)
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, stored.GetOperationInitialize().GetAction())
		assert.Equal(t, "", stored.GetOperationInitialize().GetRepositoryId())
		assert.Equal(t, "", stored.GetOperationInitialize().GetErrorMessage())
	})

	t.Run("ErrRepoNotFound with allowInit=false does not call Init and returns TaskRetryError", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/uninit"}
		fake := &fakeRepoOrchestrator{
			existsErr: fmt.Errorf("probe: %w", restic.ErrRepoNotFound),
			repoGUID:  discoveredGUID,
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		var resolvedCalls int
		runner.commitRepoGUIDFn = func(string, string, string) (*v1.Repo, bool, error) {
			resolvedCalls++
			return nil, false, nil
		}
		task := NewPendingInitializeTask(repo, false, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.Contains(t, retryErr.Err.Error(), "/srv/uninit")
		assert.Contains(t, retryErr.Err.Error(), "auto-initialize disabled")
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, st.Op.GetOperationInitialize().GetAction())
		assert.Equal(t, "/srv/uninit", st.Op.GetOperationInitialize().GetRepositoryUri())
		assert.Equal(t, int32(0), st.Op.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, `repository not found at "/srv/uninit" (auto-initialize disabled)`, st.Op.GetOperationInitialize().GetErrorMessage())
		assert.Equal(t, 1, fake.existsCalls)
		assert.Equal(t, 0, fake.initCalls)
		assert.Equal(t, 0, resolvedCalls)
	})

	t.Run("ErrRepoNotFound with allowInit=true initializes repo with output logref and calls CommitRepoGUID", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/new"}
		fake := &fakeRepoOrchestrator{
			existsErr:  restic.ErrRepoNotFound,
			initOutput: "created restic repository\n",
			repoGUID:   discoveredGUID,
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		var resolvedGUID string
		runner.commitRepoGUIDFn = func(repoID, uri, guid string) (*v1.Repo, bool, error) {
			resolvedGUID = guid
			return &v1.Repo{Id: repoID, Uri: uri, Guid: guid}, true, nil
		}
		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)
		st.Op.DisplayMessage = "running after 1 retries"

		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, 1, fake.existsCalls)
		assert.Equal(t, 1, fake.initCalls)
		assert.Equal(t, discoveredGUID, resolvedGUID)
		assert.Equal(t, discoveredGUID, st.Op.RepoGuid)
		assert.Equal(t, "", st.Op.DisplayMessage)
		assert.Equal(t, v1.OperationInitialize_ACTION_INITIALIZED, st.Op.GetOperationInitialize().GetAction())
		assert.Equal(t, discoveredGUID, st.Op.GetOperationInitialize().GetRepositoryId())
		assert.Equal(t, "/srv/new", st.Op.GetOperationInitialize().GetRepositoryUri())
		assert.Equal(t, int32(0), st.Op.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetErrorMessage())
		assert.Equal(t, "test-logref", st.Op.GetOperationInitialize().GetOutputLogref())
	})

	t.Run("ErrRepoNotFound with allowInit=true Init failure returns TaskRetryError and preserves output logref", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/new"}
		fake := &fakeRepoOrchestrator{
			existsErr: restic.ErrRepoNotFound,
			onInit: func(ctx context.Context, output io.Writer) error {
				_, _ = io.WriteString(output, "init stderr output\n")
				return errors.New("permission denied")
			},
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.Contains(t, retryErr.Err.Error(), "permission denied")
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, st.Op.GetOperationInitialize().GetAction())
		assert.Equal(t, "/srv/new", st.Op.GetOperationInitialize().GetRepositoryUri())
		assert.Contains(t, st.Op.GetOperationInitialize().GetErrorMessage(), "permission denied")
		assert.Equal(t, "test-logref", st.Op.GetOperationInitialize().GetOutputLogref())
		assert.Equal(t, "", st.Op.RepoGuid)
	})

	t.Run("JSON exit_error populates structured ErrorCode and ErrorMessage with empty OutputLogref", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/bad"}
		fake := &fakeRepoOrchestrator{
			existsErr: restic.ErrRepoNotFound,
			initErr: &restic.ErrorWithOutput{
				Err:    errors.New("exit status 1"),
				Output: `{"message_type":"exit_error","code":1,"message":"Fatal: Fatal: create repository at /srv/bad failed: permission denied"}` + "\n",
			},
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		initOp := st.Op.GetOperationInitialize()
		require.NotNil(t, initOp)
		assert.Equal(t, v1.OperationInitialize_ACTION_UNKNOWN, initOp.GetAction())
		assert.Equal(t, "/srv/bad", initOp.GetRepositoryUri())
		assert.Equal(t, int32(1), initOp.GetErrorCode())
		assert.Equal(t, "create repository at /srv/bad failed: permission denied", initOp.GetErrorMessage())
		assert.Equal(t, "", initOp.GetOutputLogref())

		stored, getErr := runner.GetOperation(st.Op.Id)
		require.NoError(t, getErr)
		assert.Equal(t, int32(1), stored.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, "create repository at /srv/bad failed: permission denied", stored.GetOperationInitialize().GetErrorMessage())
		assert.Equal(t, "", stored.GetOperationInitialize().GetOutputLogref())
	})

	t.Run("ErrRepoNotFound with allowInit=true empty RepoGUID returns TaskRetryError", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/new"}
		fake := &fakeRepoOrchestrator{
			existsErr: restic.ErrRepoNotFound,
			repoGUID:  "",
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.Contains(t, retryErr.Err.Error(), "empty guid")
	})

	t.Run("non-ErrRepoNotFound probe error never calls Init even when allowInit=true", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "sftp:nas:/backups"}
		wrongPasswordErr := errors.New("wrong password or no key found")
		fake := &fakeRepoOrchestrator{
			existsErr: wrongPasswordErr,
			repoGUID:  discoveredGUID,
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.ErrorIs(t, retryErr.Err, wrongPasswordErr)
		assert.Equal(t, 1, fake.existsCalls)
		assert.Equal(t, 0, fake.initCalls)
	})

	t.Run("GetRepoOrchestrator error returns TaskRetryError and skips hooks", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/missing"}
		runner := setupTestRunner(t, newTestConfig(repo), nil) // nil orchestrator triggers error

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
	})

	t.Run("context cancellation returns ctx.Err without TaskRetryError", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/offline"}
		ctx, cancel := context.WithCancel(context.Background())
		fake := &fakeRepoOrchestrator{
			onExists: func(attemptCtx context.Context) error {
				cancel()
				return attemptCtx.Err()
			},
		}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(ctx, st, runner)
		require.ErrorIs(t, err, context.Canceled)
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr), "cancelled context must not wrap in TaskRetryError")
		assert.Equal(t, int32(0), st.Op.GetOperationInitialize().GetErrorCode())
		assert.Equal(t, "", st.Op.GetOperationInitialize().GetErrorMessage())
	})

	t.Run("already cancelled context exits immediately without probing", func(t *testing.T) {
		t.Parallel()

		repo := &v1.Repo{Id: "repo1", Uri: "/srv/offline"}
		fake := &fakeRepoOrchestrator{}
		runner := setupTestRunner(t, newTestConfig(repo), fake)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		task := NewPendingInitializeTask(repo, true, 10*time.Millisecond, 50*time.Millisecond)
		st := nextAndCreate(t, task, runner)

		err := task.Run(ctx, st, runner)
		require.ErrorIs(t, err, context.Canceled)
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr))
		assert.Equal(t, 0, fake.existsCalls)
	})
}

func TestPendingInitializeTaskAttemptTimeoutReturnsRetryError(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Uri: "sftp:offline:/backups"}
	runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{
		onExists: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		task := NewPendingInitializeTask(repo, true, 15*time.Second, 15*time.Minute)
		st := nextAndCreate(t, task, runner)

		err := task.Run(t.Context(), st, runner)
		var retryErr *TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		assert.ErrorIs(t, retryErr.Err, context.DeadlineExceeded)
		assert.Equal(t, initializeTimeout, time.Since(start))
	})
}

func TestPendingInitializeTaskSkipsNotifyErrorOnRetryWithNonEmptyGUID(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "legacy-repo", Guid: "placeholder-guid", Uri: "/srv/offline"}
	fake := &fakeRepoOrchestrator{
		onExists: func(ctx context.Context) error {
			return errors.New("backend offline")
		},
	}
	runner := setupTestRunner(t, newTestConfig(repo), fake)

	task := NewPendingInitializeTask(repo, false, 15*time.Second, 15*time.Minute)
	st := nextAndCreate(t, task, runner)

	err := task.Run(context.Background(), st, runner)
	var retryErr *TaskRetryError
	require.ErrorAs(t, err, &retryErr)
	assert.Equal(t, "placeholder-guid", st.Op.GetRepoGuid())
	assert.Equal(t, ScopeStatusRetrying, ClassifyScopeError(context.Background(), err))
}

func TestPendingInitializeTaskSeparateExistsAndInitTimeouts(t *testing.T) {
	t.Parallel()
	wait := func(ctx context.Context, d time.Duration, res error) error {
		select {
		case <-time.After(d):
			return res
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	repo := &v1.Repo{Id: "repo1", Uri: "sftp:slow:/backups"}
	for i, delay := range []time.Duration{20 * time.Second, 2 * initializeTimeout} {
		runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{repoGUID: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef", onExists: func(ctx context.Context) error { return wait(ctx, 25*time.Second, restic.ErrRepoNotFound) }, onInit: func(ctx context.Context, _ io.Writer) error { return wait(ctx, delay, nil) }})
		synctest.Test(t, func(t *testing.T) {
			start, task := time.Now(), NewPendingInitializeTask(repo, true, 15*time.Second, 15*time.Minute)
			err := task.Run(t.Context(), nextAndCreate(t, task, runner), runner)
			if i == 1 {
				assert.IsType(t, &TaskRetryError{}, err)
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, 25*time.Second+initializeTimeout, time.Since(start))
			} else {
				require.NoError(t, err)
				assert.Equal(t, 45*time.Second, time.Since(start))
			}
		})
	}
}
