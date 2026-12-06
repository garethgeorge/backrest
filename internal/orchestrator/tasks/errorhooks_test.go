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

func countConditionCalls(calls []hookCall, cond v1.Hook_Condition) int {
	count := 0
	for _, c := range calls {
		if slices.Contains(c.Events, cond) {
			count++
		}
	}
	return count
}

func findCallForCondition(calls []hookCall, cond v1.Hook_Condition) (hookCall, bool) {
	for _, c := range calls {
		if slices.Contains(c.Events, cond) {
			return c, true
		}
	}
	return hookCall{}, false
}

func TestBackupTaskErrorHookPaths(t *testing.T) {
	t.Parallel()

	rclone403Err := errors.New("command \"/bin/restic unlock\" failed: exit status 1\nOutput:\nrclone: CRITICAL: read metadata failed: 403 Forbidden")

	tests := []struct {
		name           string
		setup          func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator)
		omitPlanInCfg  bool
		wantErrSubstr  string
		wantAnyErrCnt  int
		wantSpecErrCnt int
		wantStartCnt   int
		wantEndCnt     int
		wantEndAfter   bool // require error conditions to precede CONDITION_SNAPSHOT_END
		wantNonNilStat bool
	}{
		{
			name: "get repo orchestrator error triggers snapshot error and any error once",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				runner.orchestrator = nil
			},
			wantErrSubstr:  "no repo orchestrator configured",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
		},
		{
			name:          "get plan error triggers snapshot error and any error once",
			omitPlanInCfg: true,
			wantErrSubstr: "plan not found",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
		},
		{
			name: "unlock error (rclone 403) triggers start, error, any error, and snapshot end",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				fake.unlockErr = rclone403Err
			},
			wantErrSubstr:  "403 Forbidden",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
			wantStartCnt:   1,
			wantEndCnt:     1,
			wantEndAfter:   true,
			wantNonNilStat: true,
		},
		{
			name: "snapshot start hook fatal error triggers error hooks",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
					if slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_START) {
						return errors.New("hook fatal")
					}
					return nil
				}
			},
			wantErrSubstr:  "hook fatal",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
			wantStartCnt:   1,
		},
		{
			name: "snapshot start hook cancel does not trigger error or end hooks",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
					if slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_START) {
						return fmt.Errorf("start hook: %w: %w", &TaskCancelledError{}, errors.New("user hook cancel"))
					}
					return nil
				}
			},
			wantErrSubstr: "task cancelled",
			wantStartCnt:  1,
		},
		{
			name: "snapshot start hook retry does not trigger error or end hooks",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				runner.onExecuteHooks = func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
					if slices.Contains(events, v1.Hook_CONDITION_SNAPSHOT_START) {
						return &TaskRetryError{Err: errors.New("retry later"), Backoff: func(int) time.Duration { return time.Minute }}
					}
					return nil
				}
			},
			wantErrSubstr: "retry later",
			wantStartCnt:  1,
		},
		{
			name: "missing final summary progress entry triggers error and end hooks",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				fake.backupResult = &restic.BackupProgressEntry{
					MessageType: "", // unknown/empty -> LastStatus == nil
					SnapshotId:  testSnapshotID,
				}
			},
			wantErrSubstr:  "expected a final backup progress entry",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
			wantStartCnt:   1,
			wantEndCnt:     1,
			wantEndAfter:   true,
			wantNonNilStat: true,
		},
		{
			name: "schedule forget failure triggers error and end hooks",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				plan.Retention = &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1},
				}
				fake.backupResult = &restic.BackupProgressEntry{
					MessageType: "summary",
					SnapshotId:  testSnapshotID,
				}
				runner.scheduleTaskErr = errors.New("queue stopped")
			},
			wantErrSubstr:  "failed to schedule forget task",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
			wantStartCnt:   1,
			wantEndCnt:     1,
			wantEndAfter:   true,
			wantNonNilStat: true,
		},
		{
			name: "schedule index snapshots failure triggers error and end hooks",
			setup: func(repo *v1.Repo, plan *v1.Plan, runner *testTaskRunner, fake *fakeRepoOrchestrator) {
				fake.backupResult = &restic.BackupProgressEntry{
					MessageType: "summary",
					SnapshotId:  testSnapshotID,
				}
				runner.scheduleTaskErr = errors.New("queue stopped")
			},
			wantErrSubstr:  "failed to schedule index snapshots task",
			wantAnyErrCnt:  1,
			wantSpecErrCnt: 1,
			wantStartCnt:   1,
			wantEndCnt:     1,
			wantEndAfter:   true,
			wantNonNilStat: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
			var cfg *v1.Config
			if tc.omitPlanInCfg {
				cfg = newTestConfig(repo)
			} else {
				cfg = newTestConfig(repo, plan)
			}
			fake := &fakeRepoOrchestrator{}
			runner := setupTestRunner(t, cfg, fake)
			if tc.setup != nil {
				tc.setup(repo, plan, runner, fake)
			}

			task := NewOneoffBackupTask(repo, plan, time.Now(), false)
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErrSubstr)

			assert.Equal(t, tc.wantStartCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_START))
			assert.Equal(t, tc.wantAnyErrCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
			assert.Equal(t, tc.wantSpecErrCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_ERROR))
			assert.Equal(t, tc.wantEndCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_END))
			assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_SUCCESS))
			assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_WARNING))

			if tc.wantAnyErrCnt > 0 {
				call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
				require.True(t, ok)
				assert.Equal(t, task.Name(), call.Vars.Task)
				assert.Contains(t, call.Vars.Error, tc.wantErrSubstr)
				if tc.wantNonNilStat {
					assert.NotNil(t, call.Vars.SnapshotStats)
				}
				if tc.wantEndAfter {
					snapErrIdx := slices.Index(call.Events, v1.Hook_CONDITION_SNAPSHOT_ERROR)
					anyErrIdx := slices.Index(call.Events, v1.Hook_CONDITION_ANY_ERROR)
					endIdx := slices.Index(call.Events, v1.Hook_CONDITION_SNAPSHOT_END)
					assert.GreaterOrEqual(t, snapErrIdx, 0)
					assert.GreaterOrEqual(t, anyErrIdx, 0)
					assert.Greater(t, endIdx, snapErrIdx)
					assert.Greater(t, endIdx, anyErrIdx)
				}
			}
		})
	}
}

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
						task = NewCheckTask(repo, PlanForSystemTasks, true)
					} else {
						task = NewPruneTask(repo, PlanForSystemTasks, true)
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

func TestForgetTaskErrorHookPaths(t *testing.T) {
	t.Parallel()

	t.Run("oneoff forget", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name          string
			omitPlanInCfg bool
			setup         func(runner *testTaskRunner, fake *fakeRepoOrchestrator)
			wantErrSubstr string
			wantStartCnt  int
		}{
			{
				name:          "get plan error triggers forget error and any error",
				omitPlanInCfg: true,
				wantErrSubstr: "plan not found",
			},
			{
				name: "legacy compat query error triggers forget error and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					runner.queryOpsErr = errors.New("oplog read failed")
				},
				wantErrSubstr: "check legacy compat mode",
			},
			{
				name: "get repo orchestrator error triggers forget error and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					runner.orchestrator = nil
				},
				wantErrSubstr: "no repo orchestrator configured",
			},
			{
				name: "unlock error triggers start, forget error, and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					fake.unlockErr = errors.New("403 Forbidden")
				},
				wantErrSubstr: "403 Forbidden",
				wantStartCnt:  1,
			},
			{
				name: "forget command error triggers start, forget error, and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					fake.forgetErr = errors.New("repo unreachable")
				},
				wantErrSubstr: "repo unreachable",
				wantStartCnt:  1,
			},
		}

		for _, tc := range tests {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
				plan := &v1.Plan{
					Id:   "plan1",
					Repo: "repo1",
					Retention: &v1.RetentionPolicy{
						Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 3},
					},
				}
				var cfg *v1.Config
				if tc.omitPlanInCfg {
					cfg = newTestConfig(repo)
				} else {
					cfg = newTestConfig(repo, plan)
				}
				fake := &fakeRepoOrchestrator{}
				runner := setupTestRunner(t, cfg, fake)
				if tc.setup != nil {
					tc.setup(runner, fake)
				}

				task := NewOneoffForgetTask(repo, plan.Id, 1, time.Now())
				st := nextAndCreate(t, task, runner)

				err := task.Run(context.Background(), st, runner)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrSubstr)

				assert.Equal(t, tc.wantStartCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_FORGET_START))
				assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
				assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_FORGET_ERROR))
				assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_FORGET_SUCCESS))

				call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
				require.True(t, ok)
				assert.Equal(t, task.Name(), call.Vars.Task)
				assert.Contains(t, call.Vars.Error, tc.wantErrSubstr)
			})
		}
	})

	t.Run("scheduled forget", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name          string
			omitRepoInCfg bool
			setup         func(runner *testTaskRunner, fake *fakeRepoOrchestrator)
			wantErrSubstr string
			wantStartCnt  int
		}{
			{
				name:          "get repo error triggers forget error and any error",
				omitRepoInCfg: true,
				wantErrSubstr: "repo not found",
			},
			{
				name: "get repo orchestrator error triggers forget error and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					runner.orchestrator = nil
				},
				wantErrSubstr: "no repo orchestrator configured",
			},
			{
				name: "unlock error triggers start, forget error, and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					fake.unlockErr = errors.New("403 Forbidden")
				},
				wantErrSubstr: "403 Forbidden",
				wantStartCnt:  1,
			},
			{
				name: "forget command error triggers start, forget error, and any error",
				setup: func(runner *testTaskRunner, fake *fakeRepoOrchestrator) {
					fake.forgetErr = errors.New("repo unreachable")
				},
				wantErrSubstr: "repo unreachable",
				wantStartCnt:  1,
			},
		}

		for _, tc := range tests {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				repo := &v1.Repo{
					Id:   "repo1",
					Guid: "guid1",
					ForgetPolicy: &v1.ForgetPolicy{
						Retention: &v1.RetentionPolicy{
							Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 3},
						},
					},
				}
				var cfg *v1.Config
				if tc.omitRepoInCfg {
					cfg = &v1.Config{Instance: "test-instance"}
				} else {
					cfg = newTestConfig(repo)
				}
				fake := &fakeRepoOrchestrator{}
				runner := setupTestRunner(t, cfg, fake)
				if tc.setup != nil {
					tc.setup(runner, fake)
				}

				task := NewScheduledForgetTask(repo, PlanForSystemTasks, true)
				st := nextAndCreate(t, task, runner)

				err := task.Run(context.Background(), st, runner)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrSubstr)

				assert.Equal(t, tc.wantStartCnt, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_FORGET_START))
				assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
				assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_FORGET_ERROR))
				assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_FORGET_SUCCESS))

				call, ok := findCallForCondition(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR)
				require.True(t, ok)
				assert.Equal(t, task.Name(), call.Vars.Task)
				assert.Contains(t, call.Vars.Error, tc.wantErrSubstr)
			})
		}
	})
}

func TestStatsAndIndexSnapshotsErrorHooks(t *testing.T) {
	t.Parallel()

	t.Run("stats get repo orchestrator error", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		runner := setupTestRunner(t, newTestConfig(repo), nil)
		task := NewStatsTask(repo, PlanForSystemTasks, true)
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
		task := NewStatsTask(repo, PlanForSystemTasks, true)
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
