package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFakeFlowRestic(t *testing.T, extraCases string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}
	path := filepath.Join(t.TempDir(), "restic")
	script := `#!/bin/sh
case "$1" in
` + extraCases + `
  snapshots)
    echo '[]'
    exit 0
    ;;
  backup)
    echo '{"message_type":"summary","files_new":1,"total_files_processed":1,"total_bytes_processed":10,"data_added":10,"snapshot_id":"deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"}'
    exit 0
    ;;
  forget)
    echo '[{"tags":[],"keep":[],"remove":[]}]'
    exit 0
    ;;
  stats)
    echo '{"total_size":123,"total_file_count":1}'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func TestFlowScopeVsBackupScopeLifetimeAndIsolation(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, "")

	var mu sync.Mutex
	var events []string
	var flowExitVars tasks.HookVars

	reg := types.DefaultRegistry().Clone()
	types.RegisterStateful(reg, &recordingScopedHandler{
		name: "scoped",
		onEnter: func(_ context.Context, ev types.EdgeEvent, hk *v1.Hook) (string, error) {
			id := hk.GetActionScopedCommand().GetEnterCommand()
			mu.Lock()
			events = append(events, "enter:"+id)
			mu.Unlock()
			return id, nil
		},
		onExit: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook, id string) error {
			mu.Lock()
			events = append(events, "exit:"+id)
			if id == "flow" {
				flowExitVars = ev.Vars
			}
			mu.Unlock()
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = nil
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}
	plan1.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
			Action:   &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "flow"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
			Action:   &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "backup"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_FORGET}},
			Action:   &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "forget"}},
		},
	}

	orch, opLog := newScopeTestOrch(t, repo1, plan1, reg)
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

	st, err := orch.CreateUnscheduledTask(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), st))

	// SCOPE_FLOW stays entered across backup + index_snapshots + forget; SCOPE_TASK_BACKUP exits BEFORE forget.
	assert.Equal(t, []string{
		"enter:flow",
		"enter:backup",
		"exit:backup",
		"enter:forget",
		"exit:forget",
		"exit:flow",
	}, events)

	// Backup-local vars must never leak onto SCOPE_FLOW exit.
	assert.Empty(t, flowExitVars.SnapshotId)
	assert.Nil(t, flowExitVars.SnapshotStats)

	// SCOPE_FLOW hooks link ParentOp to root backup op.
	var flowHookParents []int64
	require.NoError(t, opLog.Query(oplog.Query{FlowID: &st.Op.FlowId}, func(op *v1.Operation) error {
		if rh := op.GetOperationRunHook(); rh != nil && rh.GetScope() == v1.Hook_SCOPE_FLOW {
			flowHookParents = append(flowHookParents, rh.GetParentOp())
		}
		return nil
	}))
	require.Len(t, flowHookParents, 2)
	assert.Equal(t, []int64{st.Op.Id, st.Op.Id}, flowHookParents)
}

func TestRunCommandDoesNotTriggerFlowHooks(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, "")

	var seen []v1.Hook_Scope
	reg := types.DefaultRegistry().Clone()
	reg.RegisterHandler(&recordingStatelessHandler{
		name: "cmd",
		fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			seen = append(seen, ev.Scope)
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT}}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "flow"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT}}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "task"}},
		},
	}

	orch, _ := newScopeTestOrch(t, repo1, nil, reg)
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

	st, err := orch.CreateUnscheduledTask(tasks.NewOneoffRunCommandTask(repo1, tasks.PlanForSystemTasks, 0, time.Now(), "version"), time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), st))
	assert.Equal(t, []v1.Hook_Scope{v1.Hook_SCOPE_TASK, v1.Hook_SCOPE_TASK}, seen)
}

func TestKeepAllForgetSkipsFlowAndTaskScopes(t *testing.T) {
	t.Parallel()

	var hookCalls int
	reg := types.DefaultRegistry().Clone()
	reg.RegisterHandler(&recordingStatelessHandler{
		name: "cmd",
		fn: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) error {
			hookCalls++
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = &v1.ForgetPolicy{
		Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true}},
	}
	repo1.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{
				{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT}},
				{Scope: v1.Hook_SCOPE_TASK_FORGET, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT}},
			},
			Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "noop"}},
		},
	}
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true}}

	orch, opLog := newScopeTestOrch(t, repo1, plan1, reg)

	st1, err := orch.CreateUnscheduledTask(tasks.NewScheduledForgetTask(repo1, tasks.PlanForSystemTasks, true), time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), st1))
	stored1, err := opLog.Get(st1.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, stored1.Status)

	st2, err := orch.CreateUnscheduledTask(tasks.NewOneoffForgetTask(repo1, plan1.Id, 0, time.Now()), time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), st2))
	stored2, err := opLog.Get(st2.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, stored2.Status)

	assert.Equal(t, 0, hookCalls)
}

func TestFollowupRetryDetachesWithoutRetryingBackupAndStatsSharesFlowID(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, "")

	reg := types.DefaultRegistry().Clone()
	reg.RegisterHandler(&recordingStatelessHandler{
		name: "cmd",
		fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Scope == v1.Hook_SCOPE_TASK_FORGET && ev.Edge == v1.Hook_EDGE_ENTER {
				return errors.New("transient forget hook failure")
			}
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = nil
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}
	plan1.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_FORGET, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
			OnError:  v1.Hook_ON_ERROR_RETRY_1MINUTE,
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "retry-forget"}},
		},
	}

	orch, opLog := newScopeTestOrch(t, repo1, plan1, reg)
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})
	orch.queue.Reset()

	st, err := orch.CreateUnscheduledTask(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), time.Now())
	require.NoError(t, err)
	// runFlow must swallow the detached followup retry error so Backup is never retried.
	require.NoError(t, orch.RunTask(context.Background(), st))

	storedBackup, err := opLog.Get(st.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, storedBackup.Status)

	queued := orch.queue.GetAll()
	require.Len(t, queued, 1)
	assert.Equal(t, tasks.TaskTypeForget, queued[0].Task.Type())
	assert.Equal(t, storedBackup.FlowId, queued[0].Op.FlowId)

	// Prune followup StatsTask shares the Prune operation's FlowId.
	pruneSt, err := orch.CreateUnscheduledTask(tasks.NewPruneTask(repo1, tasks.PlanForSystemTasks, true), time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), pruneSt))

	var statsFlowID int64
	require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if op.GetOperationStats() != nil {
			statsFlowID = op.FlowId
		}
		return nil
	}))
	assert.Equal(t, pruneSt.Op.FlowId, statsFlowID)
}

func TestCancelFollowupDoesNotCorruptBackupAndCallbackWaitsForFullFlow(t *testing.T) {
	t.Parallel()
	forgetStarted := filepath.Join(t.TempDir(), "forget-started")
	fakeRestic := writeFakeFlowRestic(t, `
  forget)
    touch "`+forgetStarted+`"
    exec sleep 30
    ;;
`)

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = nil
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}

	orch, opLog := newScopeTestOrch(t, repo1, plan1, types.DefaultRegistry().Clone())
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go orch.runLoop(ctx)

	done := make(chan error, 1)
	backupOpID, err := orch.ScheduleTask(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), tasks.TaskPriorityInteractive, func(e error) {
		done <- e
	})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(forgetStarted)
		return statErr == nil
	}, 5*time.Second, 20*time.Millisecond, "followup forget never started")

	// Backup callback must still be blocked waiting for the full flow.
	select {
	case e := <-done:
		t.Fatalf("backup callback returned before followup finished: %v", e)
	default:
	}

	var forgetOpID int64
	require.Eventually(t, func() bool {
		_ = opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationForget() != nil && op.Status == v1.OperationStatus_STATUS_INPROGRESS {
				forgetOpID = op.Id
			}
			return nil
		})
		return forgetOpID != 0
	}, 2*time.Second, 20*time.Millisecond)

	require.NoError(t, orch.CancelOperation(forgetOpID, v1.OperationStatus_STATUS_USER_CANCELLED))

	select {
	case e := <-done:
		require.Error(t, e)
		assert.True(t, errors.Is(e, tasks.TaskCancelledError{}))
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for flow completion callback")
	}

	storedBackup, err := opLog.Get(backupOpID)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, storedBackup.Status)
	storedForget, err := opLog.Get(forgetOpID)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, storedForget.Status)
}

func TestDynamicFollowupStepsExecuteAndOplessHooksInheritFlowID(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, `
  snapshots)
    echo 'Fatal: index boom' >&2
    exit 1
    ;;
`)

	var mu sync.Mutex
	var stepOrder []string
	var indexErrFlowID int64

	reg := types.DefaultRegistry().Clone()
	reg.RegisterHandler(&recordingStatelessHandler{
		name: "cmd",
		fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			mu.Lock()
			if ev.Scope == v1.Hook_SCOPE_TASK && ev.Edge == v1.Hook_EDGE_EXIT_ERROR {
				indexErrFlowID = 1 // recorded via oplog query below
			}
			mu.Unlock()
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "alert"}},
		},
	}
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}

	orch, opLog := newScopeTestOrch(t, repo1, plan1, reg)
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

	// Op-less IndexSnapshots failure hook inherits root backup's FlowId.
	st, err := orch.CreateUnscheduledTask(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), time.Now())
	require.NoError(t, err)
	require.Error(t, orch.RunTask(context.Background(), st))
	require.Equal(t, int64(1), indexErrFlowID)

	var hookFlowIDs []int64
	require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if rh := op.GetOperationRunHook(); rh != nil && rh.GetEdge() == v1.Hook_EDGE_EXIT_ERROR {
			hookFlowIDs = append(hookFlowIDs, op.FlowId)
		}
		return nil
	}))
	require.NotEmpty(t, hookFlowIDs)
	assert.Equal(t, st.Op.FlowId, hookFlowIDs[0])

	// Dynamic follow-up step appended inside a follow-up step still executes.
	now := time.Now()
	step2 := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeStats, TaskName: "step2", TaskRepo: repo1, TaskPlanID: tasks.PlanForSystemTasks},
		RunAt:    now,
		Do: func(_ context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			stepOrder = append(stepOrder, "step2")
			return nil
		},
	}
	step1 := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeStats, TaskName: "step1", TaskRepo: repo1, TaskPlanID: tasks.PlanForSystemTasks},
		RunAt:    now,
		Do: func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
			stepOrder = append(stepOrder, "step1")
			return r.AddFlowStep(step2)
		},
	}
	root := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "root", TaskRepo: repo1, TaskPlanID: plan1.Id},
		RunAt:    now,
		ProtoOp:  &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
			stepOrder = append(stepOrder, "root")
			return r.AddFlowStep(step1)
		},
	}
	rootSt, err := orch.CreateUnscheduledTask(root, time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), rootSt))
	assert.Equal(t, []string{"root", "step1", "step2"}, stepOrder)
}

func TestCancelFollowupSuppressesFlowErrorHookAndSkipsSubsequentFollowups(t *testing.T) {
	t.Parallel()
	forgetStarted := filepath.Join(t.TempDir(), "forget-started")
	fakeRestic := writeFakeFlowRestic(t, `
  forget)
    touch "`+forgetStarted+`"
    exec sleep 30
    ;;
`)

	var mu sync.Mutex
	var flowEdges []v1.Hook_Edge
	var step2Ran bool

	reg := types.DefaultRegistry().Clone()
	reg.RegisterHandler(&recordingStatelessHandler{
		name: "cmd",
		fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Scope == v1.Hook_SCOPE_FLOW {
				mu.Lock()
				flowEdges = append(flowEdges, ev.Edge)
				mu.Unlock()
			}
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = nil
	repo1.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT}}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "flow-alert"}},
		},
	}
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}

	orch, opLog := newScopeTestOrch(t, repo1, plan1, reg)
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

	now := time.Now()
	step2 := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeStats, TaskName: "step2", TaskRepo: repo1, TaskPlanID: tasks.PlanForSystemTasks},
		RunAt:    now,
		Do: func(_ context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			step2Ran = true
			return nil
		},
	}
	root := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "root", TaskRepo: repo1, TaskPlanID: plan1.Id},
		RunAt:    now,
		ProtoOp:  &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
			_ = r.AddFlowStep(tasks.NewOneoffForgetTask(repo1, plan1.Id, 0, time.Now()))
			return r.AddFlowStep(step2)
		},
	}

	rootSt, err := orch.CreateUnscheduledTask(root, time.Now())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		done <- orch.RunTask(context.Background(), rootSt)
	}()

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(forgetStarted)
		return statErr == nil
	}, 5*time.Second, 20*time.Millisecond)

	var forgetOpID int64
	require.Eventually(t, func() bool {
		_ = opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationForget() != nil && op.Status == v1.OperationStatus_STATUS_INPROGRESS {
				forgetOpID = op.Id
			}
			return nil
		})
		return forgetOpID != 0
	}, 2*time.Second, 20*time.Millisecond)

	require.NoError(t, orch.CancelOperation(forgetOpID, v1.OperationStatus_STATUS_USER_CANCELLED))
	err = <-done
	require.Error(t, err)
	assert.True(t, errors.Is(err, tasks.TaskCancelledError{}))
	assert.False(t, step2Ran, "subsequent follow-up must not run after explicit follow-up cancellation")
	assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT}, flowEdges, "SCOPE_FLOW must not fire EDGE_EXIT_ERROR on follow-up cancel")
}

func TestSuppressRetryOnCancelStripsTaskRetryError(t *testing.T) {
	t.Parallel()
	orch := &Orchestrator{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	retryErr := &tasks.TaskRetryError{
		Err:     errors.New("transient hook error"),
		Backoff: func(int) time.Duration { return time.Minute },
	}
	got := orch.suppressRetryOnCancel(ctx, retryErr, v1.OperationStatus_STATUS_USER_CANCELLED)
	require.Error(t, got)
	assert.True(t, errors.Is(got, tasks.TaskCancelledError{}))
	var matchedRetry *tasks.TaskRetryError
	assert.False(t, errors.As(got, &matchedRetry), "cancelled retry must not retain *TaskRetryError in error chain")

	plainErr := errors.New("boom")
	gotPlain := orch.suppressRetryOnCancel(ctx, plainErr, v1.OperationStatus_STATUS_USER_CANCELLED)
	assert.True(t, errors.Is(gotPlain, tasks.TaskCancelledError{}))
	assert.True(t, errors.Is(gotPlain, plainErr), "non-retry errors must stay wrapped")
}
