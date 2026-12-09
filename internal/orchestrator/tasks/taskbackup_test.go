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

func TestBackupTaskRun(t *testing.T) {
	tests := []struct {
		name          string
		dryRun        bool
		fake          *fakeRepoOrchestrator
		repo          *v1.Repo
		plan          *v1.Plan
		wantErr       bool
		wantHooks     []v1.Hook_Condition
		wantNotHooks  []v1.Hook_Condition
		wantScheduled []string // expected scheduled task types
	}{
		{
			name: "successful backup with retention",
			fake: &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType:         "summary",
					SnapshotId:          testSnapshotID,
					TotalBytesProcessed: 1000,
				},
			},
			plan: &v1.Plan{
				Id:   "plan1",
				Repo: "repo1",
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
				},
			},
			wantHooks:     []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SUCCESS, v1.Hook_CONDITION_SNAPSHOT_END},
			wantScheduled: []string{"forget", "index_snapshots"},
		},
		{
			name: "successful backup no retention",
			fake: &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType:         "summary",
					SnapshotId:          testSnapshotID,
					TotalBytesProcessed: 1000,
				},
			},
			plan: &v1.Plan{
				Id:   "plan1",
				Repo: "repo1",
			},
			wantHooks:     []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SUCCESS, v1.Hook_CONDITION_SNAPSHOT_END},
			wantScheduled: []string{"index_snapshots"},
		},
		{
			name: "successful backup with keep-all retention skips per-plan forget",
			fake: &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType:         "summary",
					SnapshotId:          testSnapshotID,
					TotalBytesProcessed: 1000,
				},
			},
			plan: &v1.Plan{
				Id:   "plan1",
				Repo: "repo1",
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
				},
			},
			wantHooks:     []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SUCCESS, v1.Hook_CONDITION_SNAPSHOT_END},
			wantScheduled: []string{"index_snapshots"},
		},
		{
			name: "successful backup with repo-level scheduled forget skips per-plan forget",
			repo: &v1.Repo{
				Id: "repo1", Guid: "guid1",
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1},
					},
				},
			},
			fake: &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType: "summary",
					SnapshotId:  testSnapshotID,
				},
			},
			plan: &v1.Plan{
				Id:   "plan1",
				Repo: "repo1",
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
				},
			},
			wantScheduled: []string{"index_snapshots"}, // no forget
		},
		{
			name:    "backup error",
			fake:    &fakeRepoOrchestrator{backupErr: fmt.Errorf("backup failed")},
			plan:    &v1.Plan{Id: "plan1", Repo: "repo1"},
			wantErr: true,
			wantHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_SNAPSHOT_START,
				v1.Hook_CONDITION_SNAPSHOT_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
				v1.Hook_CONDITION_SNAPSHOT_END,
			},
		},
		{
			name:    "unlock error",
			fake:    &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			plan:    &v1.Plan{Id: "plan1", Repo: "repo1"},
			wantErr: true,
			wantHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_SNAPSHOT_START,
				v1.Hook_CONDITION_SNAPSHOT_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
				v1.Hook_CONDITION_SNAPSHOT_END,
			},
		},
		{
			name:   "dry run backup",
			dryRun: true,
			fake: &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType: "summary",
					SnapshotId:  testSnapshotID,
				},
			},
			plan:          &v1.Plan{Id: "plan1", Repo: "repo1"},
			wantScheduled: nil,
		},
		{
			name: "skip if unchanged",
			fake: &fakeRepoOrchestrator{
				backupResult: &restic.BackupProgressEntry{
					MessageType: "summary",
					SnapshotId:  "", // empty = no changes
				},
			},
			plan:          &v1.Plan{Id: "plan1", Repo: "repo1"},
			wantHooks:     []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SKIPPED, v1.Hook_CONDITION_SNAPSHOT_END},
			wantScheduled: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := tc.repo
			if repo == nil {
				repo = &v1.Repo{Id: "repo1", Guid: "guid1"}
			}
			cfg := newTestConfig(repo, tc.plan)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffBackupTask(repo, tc.plan, time.Now(), tc.dryRun)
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
			for _, cond := range tc.wantNotHooks {
				assert.False(t, hookContains(runner.hookCalls, cond), "unexpected hook %v", cond)
			}

			var scheduledTypes []string
			for _, s := range runner.scheduledTasks {
				scheduledTypes = append(scheduledTypes, s.Task.Type())
			}
			if tc.wantScheduled != nil {
				assert.Equal(t, tc.wantScheduled, scheduledTypes)
			}
		})
	}
}

type fakeBackupPathResolver struct {
	resolveFn func(ctx context.Context, plan *v1.Plan) ([]string, []string, error)
}

func (f *fakeBackupPathResolver) ResolveBackupPaths(ctx context.Context, plan *v1.Plan) ([]string, []string, error) {
	return f.resolveFn(ctx, plan)
}

func TestBackupTaskWithPathResolver(t *testing.T) {
	t.Run("resolves paths without mutating original plan", func(t *testing.T) {
		var events []string
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{
			Id:    "docker-plan",
			Repo:  "repo1",
			Paths: []string{"/original/direct"},
			Docker: &v1.DockerPlanConfig{
				Containers: []*v1.DockerContainerTarget{
					{
						ContainerName:  "pg",
						AutoSyncMounts: true,
					},
				},
			},
		}
		cfg := newTestConfig(repo, plan)
		var capturedPaths []string
		fake := &fakeRepoOrchestrator{
			backupResult: &restic.BackupProgressEntry{
				MessageType: "summary",
				SnapshotId:  testSnapshotID,
			},
			onBackup: func(p *v1.Plan, paths []string) {
				events = append(events, "backup")
				capturedPaths = append([]string(nil), paths...)
			},
		}
		runner := setupTestRunner(t, cfg, fake)
		runner.onExecuteHooks = func(ctx context.Context, conds []v1.Hook_Condition, vars HookVars) error {
			for _, c := range conds {
				if c == v1.Hook_CONDITION_SNAPSHOT_START {
					events = append(events, "hook_start")
				}
				if c == v1.Hook_CONDITION_SNAPSHOT_END {
					events = append(events, "hook_end")
				}
			}
			return nil
		}
		runner.backupPathResolver = &fakeBackupPathResolver{
			resolveFn: func(ctx context.Context, p *v1.Plan) ([]string, []string, error) {
				events = append(events, "resolve")
				return []string{"/original/direct", "/data/docker-staging/docker-plan/var/lib/pg"}, nil, nil
			},
		}

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, []string{"/original/direct", "/data/docker-staging/docker-plan/var/lib/pg"}, capturedPaths)
		assert.Equal(t, []string{"/original/direct"}, plan.Paths, "original plan paths must not be mutated")
		assert.Equal(t, []string{"hook_start", "resolve", "backup", "hook_end"}, events)
	})

	t.Run("resolver error fails backup before repo.Backup", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{
			Id:   "docker-plan",
			Repo: "repo1",
		}
		cfg := newTestConfig(repo, plan)
		backupCalled := false
		fake := &fakeRepoOrchestrator{
			onBackup: func(p *v1.Plan, paths []string) {
				backupCalled = true
			},
		}
		runner := setupTestRunner(t, cfg, fake)
		runner.backupPathResolver = &fakeBackupPathResolver{
			resolveFn: func(ctx context.Context, p *v1.Plan) ([]string, []string, error) {
				return nil, nil, fmt.Errorf("no readable mounts")
			},
		}

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)
		err := task.Run(context.Background(), st, runner)
		require.Error(t, err)
		assert.False(t, backupCalled)
	})

	t.Run("resolver warnings mark operation WARNING and fire warning hook", func(t *testing.T) {
		var seenConditions []v1.Hook_Condition
		var seenVarsError string
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{
			Id:   "docker-plan",
			Repo: "repo1",
			Docker: &v1.DockerPlanConfig{
				Containers: []*v1.DockerContainerTarget{
					{ContainerName: "pg", AutoSyncMounts: true},
				},
			},
		}
		cfg := newTestConfig(repo, plan)
		fake := &fakeRepoOrchestrator{
			backupResult: &restic.BackupProgressEntry{
				MessageType: "summary",
				SnapshotId:  testSnapshotID,
			},
		}
		runner := setupTestRunner(t, cfg, fake)
		runner.onExecuteHooks = func(ctx context.Context, conds []v1.Hook_Condition, vars HookVars) error {
			seenConditions = append(seenConditions, conds...)
			if vars.Error != "" {
				seenVarsError = vars.Error
			}
			return nil
		}
		runner.backupPathResolver = &fakeBackupPathResolver{
			resolveFn: func(ctx context.Context, p *v1.Plan) ([]string, []string, error) {
				return []string{"/srv/pg/data"}, []string{"Skipped vol-only:/data — Path /var/lib/docker/volumes/vol/_data is not readable"}, nil
			},
		}

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		assert.Equal(t, v1.OperationStatus_STATUS_WARNING, st.Op.Status)
		assert.Contains(t, st.Op.DisplayMessage, "Skipped vol-only:/data")
		assert.Contains(t, seenVarsError, "Skipped vol-only:/data")
		assert.Contains(t, seenConditions, v1.Hook_CONDITION_SNAPSHOT_WARNING)
		assert.Contains(t, seenConditions, v1.Hook_CONDITION_SNAPSHOT_END)
		assert.NotContains(t, seenConditions, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
	})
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
			name:           "get plan error triggers snapshot error and any error once",
			omitPlanInCfg:  true,
			wantErrSubstr:  "plan not found",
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
						return fmt.Errorf("start hook: %w: %w", TaskCancelledError{}, errors.New("user hook cancel"))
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

func TestBackupTaskFollowUpScheduleErrorsPreserveOutcome(t *testing.T) {
	t.Parallel()

	t.Run("schedule forget failure after full backup logs without error hooks", func(t *testing.T) {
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
			backupResult: &restic.BackupProgressEntry{
				MessageType: "summary",
				SnapshotId:  testSnapshotID,
			},
		}
		runner := setupTestRunner(t, newTestConfig(repo, plan), fake)
		runner.scheduleTaskErr = errors.New("queue stopped")

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)

		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_ERROR))
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_START))
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_SUCCESS))
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_END))
	})

	t.Run("schedule index failure after partial backup preserves STATUS_WARNING", func(t *testing.T) {
		t.Parallel()
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		fake := &fakeRepoOrchestrator{
			backupErr: restic.ErrPartialBackup,
			backupResult: &restic.BackupProgressEntry{
				MessageType: "summary",
				SnapshotId:  testSnapshotID,
			},
		}
		runner := setupTestRunner(t, newTestConfig(repo, plan), fake)
		runner.scheduleTaskErr = errors.New("queue stopped")

		task := NewOneoffBackupTask(repo, plan, time.Now(), false)
		st := nextAndCreate(t, task, runner)

		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Equal(t, v1.OperationStatus_STATUS_WARNING, st.Op.Status)
		assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_ANY_ERROR))
		assert.Equal(t, 0, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_ERROR))
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_WARNING))
		assert.Equal(t, 1, countConditionCalls(runner.hookCalls, v1.Hook_CONDITION_SNAPSHOT_END))
	})
}
