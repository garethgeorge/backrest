package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckAndPruneErrorHookPaths(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"check", "prune"} {
		kind := kind
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			specErrCond := v1.Hook_CONDITION_CHECK_ERROR
			startCond := v1.Hook_CONDITION_CHECK_START
			successCond := v1.Hook_CONDITION_CHECK_SUCCESS
			if kind == "prune" {
				specErrCond = v1.Hook_CONDITION_PRUNE_ERROR
				startCond = v1.Hook_CONDITION_PRUNE_START
				successCond = v1.Hook_CONDITION_PRUNE_SUCCESS
			}

			tests := []struct {
				name           string
				setup          func(runner *testTaskRunner, fake *fakeRepoOrchestrator)
				wantErrSubstr  string
				wantStartCnt   int
				wantAnyErrCnt  int
				wantSpecErrCnt int
			}{
				{
					name: "get repo orchestrator error",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						runner.orchestrator = nil
					},
					wantErrSubstr:  "couldn't get repo",
					wantAnyErrCnt:  1,
					wantSpecErrCnt: 1,
				},
				{
					name: "unlock error",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						fake.unlockErr = errors.New("403 Forbidden")
					},
					wantErrSubstr:  "403 Forbidden",
					wantStartCnt:   1,
					wantAnyErrCnt:  1,
					wantSpecErrCnt: 1,
				},
				{
					name: "logref writer error",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						runner.logrefWriterErr = errors.New("disk full")
					},
					wantErrSubstr:  "create logref writer",
					wantStartCnt:   1,
					wantAnyErrCnt:  1,
					wantSpecErrCnt: 1,
				},
				{
					name: "update operation error",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						runner.updateOpErr = errors.New("sqlite error")
					},
					wantErrSubstr:  "update operation",
					wantStartCnt:   1,
					wantAnyErrCnt:  1,
					wantSpecErrCnt: 1,
				},
				{
					name: "command execution error sets task and error vars",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						fake.checkErr = errors.New("check command failed")
						fake.pruneErr = errors.New("prune command failed")
					},
					wantErrSubstr:  "command failed",
					wantStartCnt:   1,
					wantAnyErrCnt:  1,
					wantSpecErrCnt: 1,
				},
				{
					name: "writer close error",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						runner.writerCloseErr = errors.New("close failed")
					},
					wantErrSubstr:  "close logref writer",
					wantStartCnt:   1,
					wantAnyErrCnt:  1,
					wantSpecErrCnt: 1,
				},
				{
					name: "start hook cancel skips error hooks",
					setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
						runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
							if slices.Contains(events, startCond) {
								return &TaskCancelledError{}
							}
							return nil
						}
					},
					wantErrSubstr: "task cancelled",
					wantStartCnt:  1,
				},
			}

			for _, tc := range tests {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
					cfg := newTestConfig(repo)
					fake := &fakeRepoOrchestrator{}
					runner := setupTestRunner(t, cfg, fake)
					tc.setup(runner, fake)

					var task Task
					if kind == "check" {
						task = NewOneoffCheckTask(repo, time.Now())
					} else {
						task = NewOneoffPruneTask(repo, time.Now())
					}
					st := nextAndCreate(t, task, runner)

					err := task.Run(context.Background(), st, runner)
					require.Error(t, err)
					assert.Contains(t, err.Error(), tc.wantErrSubstr)

					assert.Equal(t, tc.wantStartCnt, countConditionCalls(runner.hookCalls, startCond))
					assert.Equal(t, tc.wantAnyErrCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
					assert.Equal(t, tc.wantSpecErrCnt, countConditionCalls(runner.hookCalls, specErrCond))
					assert.Equal(t, 0, countConditionCalls(runner.hookCalls, successCond))

					if tc.wantAnyErrCnt > 0 {
						call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
						require.True(t, ok)
						assert.Equal(t, task.Name(), call.Vars.Task)
						assert.Contains(t, call.Vars.Error, tc.wantErrSubstr)
					}
				})
			}
		})
	}
}

func TestStatsAndIndexSnapshotsErrorHooks(t *testing.T) {
	t.Parallel()

	t.Run("stats get repo orchestrator error", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), nil)
		task := NewOneoffStatsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
		require.True(t, ok)
		assert.Equal(t, task.Name(), call.Vars.Task)
		assert.Contains(t, call.Vars.Error, "no repo orchestrator configured")
	})

	t.Run("stats command error", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{statsErr: errors.New("403 Forbidden")})
		task := NewOneoffStatsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
		require.True(t, ok)
		assert.Equal(t, task.Name(), call.Vars.Task)
		assert.Contains(t, call.Vars.Error, "403 Forbidden")
	})

	t.Run("index snapshots get repo orchestrator error", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), nil)
		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
		require.True(t, ok)
		assert.Equal(t, task.Name(), call.Vars.Task)
		assert.Contains(t, call.Vars.Error, "no repo orchestrator configured")
	})

	t.Run("index snapshots error", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{snapshotsErr: errors.New("403 Forbidden")})
		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)

		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
		require.True(t, ok)
		assert.Equal(t, task.Name(), call.Vars.Task)
		assert.Contains(t, call.Vars.Error, "403 Forbidden")
	})
}

func TestContextCancellationSuppressesErrorHooks(t *testing.T) {
	t.Parallel()

	t.Run("backup cancelled after snapshot start suppresses error hooks and runs SNAPSHOT_END with active ctx", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}

		for _, backupErr := range []error{
			context.Canceled,
			errors.New("command killed: exit code -1"),
		} {
			fake := &fakeRepoOrchestrator{backupErr: backupErr}
			runner := setupTestRunner(t, newTestConfig(repo, plan), fake)

			var endHookCtxErr error
			ctx, cancel := context.WithCancel(context.Background())
			runner.onExecuteHooks = func(hCtx context.Context, events []v1.Hook_Condition, vars HookVars) error {
				if slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_START) {
					cancel() // cancel task ctx during execution
				}
				if slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_END) {
					endHookCtxErr = hCtx.Err()
				}
				return nil
			}

			task := NewOneoffBackupTask(repo, plan, time.Now(), false)
			st := nextAndCreate(t, task, runner)
			err := task.Run(ctx, st, runner)
			require.Error(t, err)

			assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_START))
			assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_END))
			assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_ERROR))
			assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
			assert.NoError(t, endHookCtxErr, "SNAPSHOT_END hook must receive non-cancelled context")
		}
	})

	t.Run("check, prune, forget, restore suppress error hooks on cancelled ctx", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{
			Id: "repo1", Guid: "guid1",
			ForgetPolicy: &v1.ForgetPolicy{
				Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}},
			},
		}
		plan := &v1.Plan{
			Id: "plan1", Repo: "repo1",
			Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}},
		}
		cfg := newTestConfig(repo, plan)

		tasksToTest := []struct {
			name    string
			make    func() Task
			errCond v1.Hook_Condition
		}{
			{"check", func() Task { return NewOneoffCheckTask(repo, time.Now()) }, v1.Hook_CONDITION_CHECK_ERROR},
			{"prune", func() Task { return NewOneoffPruneTask(repo, time.Now()) }, v1.Hook_CONDITION_PRUNE_ERROR},
			{"oneoff_forget", func() Task { return NewOneoffForgetTask(repo, plan.Id, 1, time.Now()) }, v1.Hook_CONDITION_FORGET_ERROR},
			{"scheduled_forget", func() Task { return NewOneoffRepoForgetTask(repo, time.Now()) }, v1.Hook_CONDITION_FORGET_ERROR},
			{"restore", func() Task {
				return NewOneoffRestoreTask(repo, plan.Id, 1, time.Now(), testSnapshotID, "/", t.TempDir())
			}, v1.Hook_CONDITION_ANY_ERROR},
		}

		for _, tc := range tasksToTest {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				fake := &fakeRepoOrchestrator{
					checkErr:   context.Canceled,
					pruneErr:   context.Canceled,
					forgetErr:  context.Canceled,
					restoreErr: context.Canceled,
				}
				runner := setupTestRunner(t, cfg, fake)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				task := tc.make()
				st := nextAndCreate(t, task, runner)
				err := task.Run(ctx, st, runner)
				require.Error(t, err)
				assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
				assert.Equal(t, 0, countConditionCalls(runner.hookCalls, tc.errCond))
			})
		}
	})

	t.Run("deadline exceeded still triggers error hooks", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{checkErr: context.DeadlineExceeded})

		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()

		task := NewOneoffCheckTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		err := task.Run(ctx, st, runner)
		require.Error(t, err)
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_CHECK_ERROR))
	})
}

func TestPostCompletionHooksDisallowRetry(t *testing.T) {
	t.Parallel()

	underlying := errors.New("webhook 500")
	makeRetryErr := func() error {
		return fmt.Errorf("hook: %w", &TaskRetryError{
			Err:     underlying,
			Backoff: func(int) time.Duration { return time.Minute },
		})
	}

	t.Run("backup SNAPSHOT_SUCCESS and SNAPSHOT_END disallow retry", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		fake := &fakeRepoOrchestrator{
			backupResult: &restic.BackupProgressEntry{MessageType: "summary", SnapshotId: testSnapshotID},
		}
		runner := setupTestRunner(t, newTestConfig(repo, plan), fake)
		runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
			if slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_SUCCESS) || slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_END) {
				return makeRetryErr()
			}
			return nil
		}

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)
		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr), "post-completion backup hook must not return TaskRetryError")
		assert.ErrorIs(t, err, underlying)
	})

	t.Run("forget FORGET_SUCCESS disallows retry", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{
			Id: "repo1", Guid: "guid1",
			ForgetPolicy: &v1.ForgetPolicy{
				Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}},
			},
		}
		runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{})
		runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
			if slices.Contains(events, v1.Hook_CONDITION_FORGET_SUCCESS) {
				return makeRetryErr()
			}
			return nil
		}

		task := NewOneoffRepoForgetTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr), "post-completion forget hook must not return TaskRetryError")
		assert.ErrorIs(t, err, underlying)
	})

	t.Run("prune PRUNE_SUCCESS disallows retry", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{})
		runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
			if slices.Contains(events, v1.Hook_CONDITION_PRUNE_SUCCESS) {
				return makeRetryErr()
			}
			return nil
		}

		task := NewOneoffPruneTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		var retryErr *TaskRetryError
		assert.False(t, errors.As(err, &retryErr), "post-completion prune hook must not return TaskRetryError")
		assert.ErrorIs(t, err, underlying)
	})
}
