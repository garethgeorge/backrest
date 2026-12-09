package tasks

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScheduledForgetTaskRun(t *testing.T) {
	defaultRepo := func() *v1.Repo {
		return &v1.Repo{
			Id: "repo1", Guid: "guid1",
			ForgetPolicy: &v1.ForgetPolicy{
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
				},
			},
		}
	}

	keepAllRepo := func() *v1.Repo {
		return &v1.Repo{
			Id: "repo1", Guid: "guid1",
			ForgetPolicy: &v1.ForgetPolicy{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
				},
			},
		}
	}

	tests := []struct {
		name          string
		repo          *v1.Repo
		force         bool
		fake          *fakeRepoOrchestrator
		wantErr       bool
		wantHooks     []v1.Hook_Condition
		wantNotHooks  []v1.Hook_Condition
		wantScheduled int
		wantKeepAllOp bool
	}{
		{
			name:          "success",
			repo:          defaultRepo(),
			force:         true,
			fake:          &fakeRepoOrchestrator{},
			wantHooks:     []v1.Hook_Condition{v1.Hook_CONDITION_FORGET_START, v1.Hook_CONDITION_FORGET_SUCCESS},
			wantScheduled: 1, // stats task
		},
		{
			name:    "forget error",
			repo:    defaultRepo(),
			force:   true,
			fake:    &fakeRepoOrchestrator{forgetErr: fmt.Errorf("forget failed")},
			wantErr: true,
			wantHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_FORGET_START,
				v1.Hook_CONDITION_FORGET_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
			},
		},
		{
			name:    "unlock error",
			repo:    defaultRepo(),
			force:   true,
			fake:    &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			wantErr: true,
			wantHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_FORGET_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
			},
		},
		{
			name:  "keep-all retention scheduled run is clean no-op",
			repo:  keepAllRepo(),
			force: false,
			fake: &fakeRepoOrchestrator{
				unlockErr: fmt.Errorf("unlock should not be called for keep-all"),
				forgetErr: fmt.Errorf("forget should not be called for keep-all"),
			},
			wantNotHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_FORGET_START,
				v1.Hook_CONDITION_FORGET_SUCCESS,
				v1.Hook_CONDITION_FORGET_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
			},
			wantScheduled: 0,
			wantKeepAllOp: true,
		},
		{
			name:  "keep-all retention forced run is clean no-op",
			repo:  keepAllRepo(),
			force: true,
			fake: &fakeRepoOrchestrator{
				unlockErr: fmt.Errorf("unlock should not be called for keep-all"),
				forgetErr: fmt.Errorf("forget should not be called for keep-all"),
			},
			wantNotHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_FORGET_START,
				v1.Hook_CONDITION_FORGET_SUCCESS,
				v1.Hook_CONDITION_FORGET_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
			},
			wantScheduled: 0,
			wantKeepAllOp: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newTestConfig(tc.repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewScheduledForgetTask(tc.repo)
			if tc.force {
				task = NewOneoffRepoForgetTask(tc.repo, time.Now())
			}
			st := nextAndCreate(t, task, runner)
			require.NotNil(t, st.Op, "expected scheduled task to produce an operation")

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

			if tc.wantKeepAllOp {
				forgetOp := st.Op.GetOperationForget()
				require.NotNil(t, forgetOp)
				assert.Empty(t, forgetOp.Forget)
				assert.True(t, forgetOp.GetPolicy().GetPolicyKeepAll())
			}

			assert.Len(t, runner.scheduledTasks, tc.wantScheduled)
		})
	}
}

func TestOneoffForgetTaskRun(t *testing.T) {
	tests := []struct {
		name         string
		retention    *v1.RetentionPolicy
		fake         *fakeRepoOrchestrator
		wantErr      bool
		wantHooks    []v1.Hook_Condition
		wantNotHooks []v1.Hook_Condition
		wantKeepAll  bool
	}{
		{
			name: "success",
			retention: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
			},
			fake:      &fakeRepoOrchestrator{},
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_FORGET_START, v1.Hook_CONDITION_FORGET_SUCCESS},
		},
		{
			name: "keep-all retention is clean no-op",
			retention: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
			},
			fake: &fakeRepoOrchestrator{
				unlockErr: fmt.Errorf("unlock should not be called for keep-all"),
				forgetErr: fmt.Errorf("forget should not be called for keep-all"),
			},
			wantNotHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_FORGET_START,
				v1.Hook_CONDITION_FORGET_SUCCESS,
				v1.Hook_CONDITION_FORGET_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
			},
			wantKeepAll: true,
		},
		{
			name:      "nil retention error triggers forget error hook without panic",
			retention: nil,
			fake: &fakeRepoOrchestrator{
				forgetErr: fmt.Errorf("forget called with nil retention policy"),
			},
			wantErr: true,
			wantHooks: []v1.Hook_Condition{
				v1.Hook_CONDITION_FORGET_START,
				v1.Hook_CONDITION_FORGET_ERROR,
				v1.Hook_CONDITION_ANY_ERROR,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			plan := &v1.Plan{
				Id:        "plan1",
				Repo:      "repo1",
				Retention: tc.retention,
			}
			cfg := newTestConfig(repo, plan)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffForgetTask(repo, plan.Id, 1, time.Now())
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

			if tc.wantKeepAll {
				forgetOp := st.Op.GetOperationForget()
				require.NotNil(t, forgetOp)
				assert.Empty(t, forgetOp.Forget)
				assert.True(t, forgetOp.GetPolicy().GetPolicyKeepAll())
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

				task := NewOneoffRepoForgetTask(repo, time.Now())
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
