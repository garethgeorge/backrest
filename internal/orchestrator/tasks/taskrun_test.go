package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSnapshotID = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"

func newTestConfig(repo *v1.Repo, plans ...*v1.Plan) *v1.Config {
	return &v1.Config{
		Instance: "test-instance",
		Repos:    []*v1.Repo{repo},
		Plans:    plans,
	}
}

func setupTestRunner(t *testing.T, cfg *v1.Config, fake *fakeRepoOrchestrator) *testTaskRunner {
	t.Helper()
	opstore, err := sqlitestore.NewMemorySqliteStore(t)
	require.NoError(t, err)
	ol, err := oplog.NewOpLog(opstore)
	require.NoError(t, err)
	runner := newTestTaskRunner(t, cfg, ol)
	if fake != nil {
		runner.orchestrator = fake
	}
	return runner
}

func nextAndCreate(t *testing.T, task Task, runner *testTaskRunner) ScheduledTask {
	t.Helper()
	st, err := task.Next(time.Now(), runner)
	require.NoError(t, err)
	st.Task = task
	if st.Op != nil {
		// Populate fields the orchestrator normally sets before storing.
		if st.Op.RepoId == "" && task.Repo() != nil {
			st.Op.RepoId = task.Repo().Id
		}
		if st.Op.RepoGuid == "" && task.Repo() != nil {
			st.Op.RepoGuid = task.Repo().Guid
		}
		if st.Op.PlanId == "" {
			st.Op.PlanId = task.PlanID()
		}
		if st.Op.InstanceId == "" {
			st.Op.InstanceId = runner.InstanceID()
		}
		if st.Op.FlowId == 0 {
			st.Op.FlowId = 1
		}
		if st.Op.UnixTimeStartMs == 0 {
			st.Op.UnixTimeStartMs = time.Now().UnixMilli()
		}
		require.NoError(t, runner.CreateOperation(st.Op))
	}
	return st
}

func hookContains(calls []hookCall, cond v1.Hook_Condition) bool {
	for _, c := range calls {
		for _, e := range c.Events {
			if e == cond {
				return true
			}
		}
	}
	return false
}

// --- PruneTask tests ---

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

			task := NewPruneTask(repo, PlanForSystemTasks, true)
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

// --- CheckTask tests ---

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

			task := NewCheckTask(repo, PlanForSystemTasks, true)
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

// --- UnlockTask tests ---

func TestUnlockTaskRun(t *testing.T) {
	tests := []struct {
		name       string
		fake       *fakeRepoOrchestrator
		wantErr    bool
		wantLogref string
		wantHooks  []v1.Hook_Condition
	}{
		{
			name:       "success without output omits logref",
			fake:       &fakeRepoOrchestrator{},
			wantLogref: "",
		},
		{
			name:       "success with output records logref",
			fake:       &fakeRepoOrchestrator{unlockOutput: "removed 1 lock\n"},
			wantLogref: "test-logref",
		},
		{
			name:      "unlock error",
			fake:      &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			wantErr:   true,
			wantHooks: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffUnlockTask(repo, time.Now())
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				unlockOp := st.Op.GetOperationUnlock()
				require.NotNil(t, unlockOp)
				assert.Equal(t, tc.wantLogref, unlockOp.OutputLogref)
			}

			for _, cond := range tc.wantHooks {
				assert.True(t, hookContains(runner.hookCalls, cond), "expected hook %v", cond)
			}
		})
	}
}

// --- InitializeTask tests ---

func TestInitializeTaskRun(t *testing.T) {
	const discoveredGUID = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	const staleGUID = "1111111111111111111111111111111111111111111111111111111111111111"

	tests := []struct {
		name             string
		initialGUID      string
		fake             *fakeRepoOrchestrator
		wantErr          bool
		wantGUID         string
		wantAction       v1.OperationInitialize_Action
		wantLogref       string
		wantErrCode      int32
		wantErrMsgSubstr string
		wantInitCalls    int
		wantHooks        []v1.Hook_Condition
	}{
		{
			name:          "initializes new repo and populates empty guid",
			initialGUID:   "",
			fake:          &fakeRepoOrchestrator{existsErr: restic.ErrRepoNotFound, repoGUID: discoveredGUID, initOutput: "initialized\n"},
			wantGUID:      discoveredGUID,
			wantAction:    v1.OperationInitialize_ACTION_INITIALIZED,
			wantLogref:    "test-logref",
			wantInitCalls: 1,
		},
		{
			name:          "initializes new repo and overwrites stale guid",
			initialGUID:   staleGUID,
			fake:          &fakeRepoOrchestrator{existsErr: restic.ErrRepoNotFound, repoGUID: discoveredGUID, initOutput: "initialized\n"},
			wantGUID:      discoveredGUID,
			wantAction:    v1.OperationInitialize_ACTION_INITIALIZED,
			wantLogref:    "test-logref",
			wantInitCalls: 1,
		},
		{
			name:          "initializes new repo without output omits logref",
			initialGUID:   "",
			fake:          &fakeRepoOrchestrator{existsErr: restic.ErrRepoNotFound, repoGUID: discoveredGUID},
			wantGUID:      discoveredGUID,
			wantAction:    v1.OperationInitialize_ACTION_INITIALIZED,
			wantLogref:    "",
			wantInitCalls: 1,
		},
		{
			name:          "connects to existing repo without running Init",
			initialGUID:   "",
			fake:          &fakeRepoOrchestrator{repoGUID: discoveredGUID},
			wantGUID:      discoveredGUID,
			wantAction:    v1.OperationInitialize_ACTION_CONNECTED_EXISTING,
			wantLogref:    "",
			wantInitCalls: 0,
		},
		{
			name:             "non-not-found Exists error fails without running Init",
			initialGUID:      "",
			fake:             &fakeRepoOrchestrator{existsErr: &restic.ErrorWithOutput{Err: fmt.Errorf("exit status 12"), Output: "Fatal: wrong password or no key found\n", Code: 12}},
			wantErr:          true,
			wantAction:       v1.OperationInitialize_ACTION_UNKNOWN,
			wantErrCode:      12,
			wantErrMsgSubstr: "wrong password or no key found",
			wantInitCalls:    0,
			wantHooks:        []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
		},
		{
			name:             "init error triggers any error hook and records structured error",
			initialGUID:      "",
			fake:             &fakeRepoOrchestrator{existsErr: restic.ErrRepoNotFound, initErr: &restic.ErrorWithOutput{Err: fmt.Errorf("exit status 1"), Output: `{"message_type":"exit_error","code":1,"message":"Fatal: Fatal: init failed"}`}},
			wantErr:          true,
			wantGUID:         "",
			wantAction:       v1.OperationInitialize_ACTION_UNKNOWN,
			wantErrCode:      1,
			wantErrMsgSubstr: "init failed",
			wantInitCalls:    1,
			wantHooks:        []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
		},
		{
			name:             "guid error fails task and triggers any error hook",
			initialGUID:      "",
			fake:             &fakeRepoOrchestrator{existsErr: restic.ErrRepoNotFound, guidErr: fmt.Errorf("config missing")},
			wantErr:          true,
			wantGUID:         "",
			wantAction:       v1.OperationInitialize_ACTION_UNKNOWN,
			wantErrMsgSubstr: "config missing",
			wantInitCalls:    1,
			wantHooks:        []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
		},
		{
			name:             "empty guid fails task and triggers any error hook",
			initialGUID:      "",
			fake:             &fakeRepoOrchestrator{existsErr: restic.ErrRepoNotFound, repoGUID: ""},
			wantErr:          true,
			wantGUID:         "",
			wantAction:       v1.OperationInitialize_ACTION_UNKNOWN,
			wantErrMsgSubstr: "empty guid",
			wantInitCalls:    1,
			wantHooks:        []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: tc.initialGUID, Uri: "/srv/repo1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffInitializeTask(repo, time.Now())
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			initOp := st.Op.GetOperationInitialize()
			require.NotNil(t, initOp)
			assert.Equal(t, tc.wantInitCalls, tc.fake.initCalls)
			assert.Equal(t, tc.wantAction, initOp.GetAction())
			assert.Equal(t, "/srv/repo1", initOp.GetRepositoryUri())

			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, tc.wantErrCode, initOp.GetErrorCode())
				assert.Contains(t, initOp.GetErrorMessage(), tc.wantErrMsgSubstr)
				assert.Equal(t, "", initOp.GetRepositoryId())
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.wantLogref, initOp.GetOutputLogref())
				assert.Equal(t, tc.wantGUID, initOp.GetRepositoryId())
				assert.Equal(t, tc.wantGUID, st.Op.RepoGuid)
				assert.Equal(t, "", st.Op.DisplayMessage)
				assert.Equal(t, int32(0), initOp.GetErrorCode())
				assert.Equal(t, "", initOp.GetErrorMessage())
			}

			for _, cond := range tc.wantHooks {
				assert.True(t, hookContains(runner.hookCalls, cond), "expected hook %v", cond)
			}
		})
	}
}

// --- StatsTask tests ---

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

			task := NewStatsTask(repo, PlanForSystemTasks, true)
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

// --- BackupTask tests ---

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

// --- ForgetSnapshot task tests ---

func TestForgetSnapshotTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "success",
			fake: &fakeRepoOrchestrator{},
		},
		{
			name:    "forget snapshot error",
			fake:    &fakeRepoOrchestrator{forgetSnapshotErr: fmt.Errorf("forget failed")},
			wantErr: true,
		},
		{
			name:    "unlock error",
			fake:    &fakeRepoOrchestrator{unlockErr: fmt.Errorf("unlock failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffForgetSnapshotTask(repo, "plan1", 1, time.Now(), testSnapshotID)
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				// On success, the task schedules an index snapshots task
				require.Len(t, runner.scheduledTasks, 1)
				assert.Equal(t, "index_snapshots", runner.scheduledTasks[0].Task.Type())
			}
		})
	}
}

// --- ScheduledForgetTask tests ---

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

			task := NewScheduledForgetTask(tc.repo, PlanForSystemTasks, tc.force)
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

// --- OneoffForgetTask tests ---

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

// --- RestoreTask tests ---

func TestRestoreTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "success",
			fake: &fakeRepoOrchestrator{
				restoreResult: &v1.RestoreProgressEntry{
					MessageType:   "summary",
					TotalFiles:    10,
					TotalBytes:    5000,
					FilesRestored: 10,
					BytesRestored: 5000,
				},
			},
		},
		{
			name:    "restore error",
			fake:    &fakeRepoOrchestrator{restoreErr: fmt.Errorf("restore failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffRestoreTask(repo, "plan1", 1, time.Now(), testSnapshotID, "/data", "/tmp/restore")
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				restoreOp := st.Op.GetOperationRestore()
				require.NotNil(t, restoreOp)
				assert.NotNil(t, restoreOp.LastStatus)
			}
		})
	}
}

// --- RunCommand tests ---

func TestRunCommandTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "success",
			fake: &fakeRepoOrchestrator{},
		},
		{
			name:    "command error",
			fake:    &fakeRepoOrchestrator{runCommandErr: fmt.Errorf("command failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			cfg := newTestConfig(repo)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffRunCommandTask(repo, "plan1", 1, time.Now(), "echo hello")
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// --- IndexSnapshots tests ---

func TestIndexSnapshotsTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "no snapshots",
			fake: &fakeRepoOrchestrator{
				snapshots: []*restic.Snapshot{},
			},
		},
		{
			name: "indexes new snapshots",
			fake: &fakeRepoOrchestrator{
				snapshots: []*restic.Snapshot{
					{
						Id:              testSnapshotID,
						Time:            time.Now().Format(time.RFC3339Nano),
						Tags:            []string{"plan:plan1", "created-by:test-instance"},
						SnapshotSummary: restic.SnapshotSummary{},
					},
				},
			},
		},
		{
			name:    "snapshots error",
			fake:    &fakeRepoOrchestrator{snapshotsErr: fmt.Errorf("snapshots failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
			cfg := newTestConfig(repo, plan)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffIndexSnapshotsTask(repo, time.Now())
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestIndexSnapshotsDeduplicationAndForget(t *testing.T) {
	const (
		snapID1 = "1111111111111111111111111111111111111111111111111111111111111111"
		snapID2 = "2222222222222222222222222222222222222222222222222222222222222222"
		snapID3 = "3333333333333333333333333333333333333333333333333333333333333333"
		snapID4 = "4444444444444444444444444444444444444444444444444444444444444444"
		snapID5 = "5555555555555555555555555555555555555555555555555555555555555555"
	)

	makeIndexOp := func(instID, origKeyID string, flowID int64, snapID string, tags []string) *v1.Operation {
		nowMs := time.Now().UnixMilli()
		return &v1.Operation{
			InstanceId:            instID,
			OriginalInstanceKeyid: origKeyID,
			RepoId:                "repo1",
			RepoGuid:              "guid1",
			PlanId:                "plan1",
			FlowId:                flowID,
			UnixTimeStartMs:       nowMs,
			UnixTimeEndMs:         nowMs + 100,
			Status:                v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:            snapID,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{
						Id:         snapID,
						UnixTimeMs: nowMs,
						Tags:       tags,
					},
				},
			},
		}
	}

	makeBackupOp := func(instID, origKeyID, snapID string) *v1.Operation {
		nowMs := time.Now().UnixMilli()
		return &v1.Operation{
			InstanceId:            instID,
			OriginalInstanceKeyid: origKeyID,
			RepoId:                "repo1",
			RepoGuid:              "guid1",
			PlanId:                "plan1",
			UnixTimeStartMs:       nowMs,
			UnixTimeEndMs:         nowMs + 100,
			Status:                v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:            snapID,
			Op: &v1.Operation_OperationBackup{
				OperationBackup: &v1.OperationBackup{},
			},
		}
	}

	t.Run("deduplicates local duplicates preferring backup flow and handles duplicate snapshots list", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		cfg := newTestConfig(repo, plan)
		nowStr := time.Now().Format(time.RFC3339Nano)
		fake := &fakeRepoOrchestrator{
			snapshots: []*restic.Snapshot{
				{Id: snapID1, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
				{Id: snapID2, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
				// Duplicate snapshot entry returned by restic Snapshots()
				{Id: snapID3, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
				{Id: snapID3, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
			},
		}
		runner := setupTestRunner(t, cfg, fake)

		backup1 := makeBackupOp("test-instance", "", snapID1)
		require.NoError(t, runner.oplog.Add(backup1))

		// Orphan index op created first, then one linked to backup1's flow.
		orphan1 := makeIndexOp("test-instance", "", 0, snapID1, []string{"plan:plan1", "created-by:test-instance"})
		linked1 := makeIndexOp("test-instance", "", backup1.FlowId, snapID1, []string{"plan:plan1", "created-by:test-instance"})
		require.NoError(t, runner.oplog.Add(orphan1, linked1))

		// Multiple unlinked duplicates without backup op: earliest op ID survives.
		dup2a := makeIndexOp("test-instance", "", 0, snapID2, []string{"plan:plan1", "created-by:test-instance"})
		dup2b := makeIndexOp("test-instance", "", 0, snapID2, []string{"plan:plan1", "created-by:test-instance"})
		dup2c := makeIndexOp("test-instance", "", 0, snapID2, []string{"plan:plan1", "created-by:test-instance"})
		require.NoError(t, runner.oplog.Add(dup2a, dup2b, dup2c))

		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		bySnap := map[string][]*v1.Operation{}
		var backups int
		require.NoError(t, runner.oplog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationBackup() != nil {
				backups++
			}
			if op.GetOperationIndexSnapshot() != nil {
				bySnap[op.SnapshotId] = append(bySnap[op.SnapshotId], op)
			}
			return nil
		}))

		assert.Equal(t, 1, backups, "backup operation must never be deleted")
		require.Len(t, bySnap[snapID1], 1)
		assert.Equal(t, linked1.Id, bySnap[snapID1][0].Id)
		assert.Equal(t, backup1.FlowId, bySnap[snapID1][0].FlowId)

		require.Len(t, bySnap[snapID2], 1)
		assert.Equal(t, dup2a.Id, bySnap[snapID2][0].Id)

		require.Len(t, bySnap[snapID3], 1)
	})

	t.Run("multihost hub keeps owner peer op over local and foreign peer duplicates and relinks standalone op", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		cfg := &v1.Config{
			Instance: "hub",
			Repos:    []*v1.Repo{repo},
			Plans:    []*v1.Plan{plan},
			Multihost: &v1.Multihost{
				AuthorizedClients: []*v1.Multihost_Peer{
					{InstanceId: "client-a", Keyid: "key-a"},
					{InstanceId: "client-b", Keyid: "key-b"},
				},
			},
		}
		nowStr := time.Now().Format(time.RFC3339Nano)
		fake := &fakeRepoOrchestrator{
			snapshots: []*restic.Snapshot{
				{Id: snapID1, Time: nowStr, Tags: []string{"plan:plan1", "created-by:client-a"}},
				{Id: snapID2, Time: nowStr, Tags: []string{"plan:plan1", "created-by:hub"}},
				{Id: snapID3, Time: nowStr, Tags: []string{"plan:plan1", "created-by:client-a"}},
			},
		}
		runner := setupTestRunner(t, cfg, fake)

		// snapID1: client-a backed up and synced, hub also created a local duplicate, client-b sent an erroneous duplicate.
		backupA := makeBackupOp("client-a", "key-a", snapID1)
		require.NoError(t, runner.oplog.Add(backupA))
		hubDup := makeIndexOp("client-a", "", 0, snapID1, []string{"plan:plan1", "created-by:client-a"})
		clientBDup := makeIndexOp("client-a", "key-b", 0, snapID1, []string{"plan:plan1", "created-by:client-a"})
		clientAOwn := makeIndexOp("client-a", "key-a", backupA.FlowId, snapID1, []string{"plan:plan1", "created-by:client-a"})
		require.NoError(t, runner.oplog.Add(hubDup, clientBDup, clientAOwn))

		// snapID2: hub backed up locally; client-b sent an erroneous remote duplicate.
		backupHub := makeBackupOp("hub", "", snapID2)
		require.NoError(t, runner.oplog.Add(backupHub))
		clientBErr := makeIndexOp("hub", "key-b", 0, snapID2, []string{"plan:plan1", "created-by:hub"})
		hubOwn := makeIndexOp("hub", "", backupHub.FlowId, snapID2, []string{"plan:plan1", "created-by:hub"})
		require.NoError(t, runner.oplog.Add(clientBErr, hubOwn))

		// snapID3: hub created a standalone local index op before client-a synced its backup op.
		standaloneLocal := makeIndexOp("client-a", "", 0, snapID3, []string{"plan:plan1", "created-by:client-a"})
		backupA3 := makeBackupOp("client-a", "key-a", snapID3)
		require.NoError(t, runner.oplog.Add(standaloneLocal, backupA3))

		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		bySnap := map[string][]*v1.Operation{}
		require.NoError(t, runner.oplog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationIndexSnapshot() != nil {
				bySnap[op.SnapshotId] = append(bySnap[op.SnapshotId], op)
			}
			return nil
		}))

		require.Len(t, bySnap[snapID1], 1)
		assert.Equal(t, clientAOwn.Id, bySnap[snapID1][0].Id)

		require.Len(t, bySnap[snapID2], 1)
		assert.Equal(t, hubOwn.Id, bySnap[snapID2][0].Id)

		require.Len(t, bySnap[snapID3], 1)
		assert.Equal(t, backupA3.FlowId, bySnap[snapID3][0].FlowId, "standalone local index op should be relinked to backup flow")
	})

	t.Run("marks all duplicate index ops forgotten when snapshot disappears from repo", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		cfg := newTestConfig(repo, plan)
		fake := &fakeRepoOrchestrator{
			snapshots: []*restic.Snapshot{}, // snapID4 & snapID5 are gone
		}
		runner := setupTestRunner(t, cfg, fake)

		opA := makeIndexOp("test-instance", "", 0, snapID4, []string{"plan:plan1"})
		opB := makeIndexOp("test-instance", "key-peer", 0, snapID4, []string{"plan:plan1"})
		// Also test nil Snapshot payload resilience in indexCurrentSnapshotIdsForRepo.
		nilPayload := &v1.Operation{
			InstanceId:      "test-instance",
			RepoId:          "repo1",
			RepoGuid:        "guid1",
			PlanId:          "plan1",
			UnixTimeStartMs: time.Now().UnixMilli(),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:      snapID5,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{},
			},
		}
		nilOuterPayload := &v1.Operation{
			InstanceId:      "test-instance",
			RepoId:          "repo1",
			RepoGuid:        "guid1",
			PlanId:          "plan1",
			UnixTimeStartMs: time.Now().UnixMilli(),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:      snapID1,
			Op:              &v1.Operation_OperationIndexSnapshot{},
		}
		require.NoError(t, runner.oplog.Add(opA, opB, nilPayload, nilOuterPayload))

		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		for _, id := range []int64{opA.Id, opB.Id, nilPayload.Id, nilOuterPayload.Id} {
			got, err := runner.GetOperation(id)
			require.NoError(t, err)
			assert.True(t, got.GetOperationIndexSnapshot().GetForgot(), "op %d should be marked forgot", id)
		}
	})

	t.Run("FlowIDForSnapshotID ignores dry runs and duplicate backup rows gracefully", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		cfg := newTestConfig(repo)
		runner := setupTestRunner(t, cfg, &fakeRepoOrchestrator{})

		dryRun := makeBackupOp("test-instance", "", snapID1)
		dryRun.GetOperationBackup().DryRun = true
		realBackup1 := makeBackupOp("test-instance", "", snapID1)
		realBackup2 := makeBackupOp("test-instance", "", snapID1)
		require.NoError(t, runner.oplog.Add(dryRun, realBackup1, realBackup2))

		flowID, err := FlowIDForSnapshotID(runner, "guid1", snapID1)
		require.NoError(t, err)
		assert.Equal(t, realBackup1.FlowId, flowID)
	})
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

func TestBackupTaskPartialBackupEdgeCases(t *testing.T) {
	t.Parallel()
	progress := make([]*restic.BackupProgressEntry, 25)
	for i := range progress {
		progress[i] = &restic.BackupProgressEntry{MessageType: "error", Item: fmt.Sprintf("/data/file-%d", i), Error: map[string]any{"message": "denied"}}
	}
	for _, tc := range []struct{ dryRun bool; snapID, wantSub string }{{true, testSnapshotID, "Dry run backup"}, {false, "", "No snapshot added"}} {
		repo, plan := &v1.Repo{Id: "repo1", Guid: "guid1"}, &v1.Plan{Id: "plan1", Repo: "repo1"}
		runner := setupTestRunner(t, newTestConfig(repo, plan), &fakeRepoOrchestrator{backupProgress: progress, backupResult: &restic.BackupProgressEntry{MessageType: "summary", SnapshotId: tc.snapID}, backupErr: restic.ErrPartialBackup})
		var seenErr string
		runner.onExecuteHooks = func(_ context.Context, _ []v1.Hook_Condition, v HookVars) error {
			if v.Error != "" { seenErr = v.Error }
			return nil
		}
		task := NewOneoffBackupTask(repo, plan, time.Now(), tc.dryRun)
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))
		assert.Len(t, st.Op.GetOperationBackup().GetErrors(), maxBackupErrorHistoryLength)
		assert.Contains(t, seenErr, "25 files")
		assert.Contains(t, st.Op.DisplayMessage, "Partial backup")
		assert.Contains(t, st.Op.DisplayMessage, tc.wantSub)
	}
}

func TestUseLegacyCompatMode(t *testing.T) {
	t.Parallel()
	r := &v1.Repo{Id: "repo1", Guid: "guid1"}
	runner := setupTestRunner(t, newTestConfig(r), &fakeRepoOrchestrator{})
	for i, tags := range [][]string{{"plan:plan1"}, {"plan:plan1", "created-by:instA"}} {
		id := makeSnapshotID(i + 1)
		require.NoError(t, runner.CreateOperation(&v1.Operation{RepoId: r.Id, RepoGuid: r.Guid, PlanId: "plan1", Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: 1000, SnapshotId: id, Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{Snapshot: &v1.ResticSnapshot{Id: id, Tags: tags}}}}))
	}
	l := runner.Logger(context.Background())
	for inst, want := range map[string]bool{"instB": false, "instA": true} {
		ok, err := UseLegacyCompatMode(l, runner, r.Guid, "plan1", inst)
		require.NoError(t, err)
		assert.Equal(t, want, ok)
	}
}
