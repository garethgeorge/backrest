package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func queuedByType(orch *Orchestrator, taskType string) []*jobHandle {
	var out []*jobHandle
	for _, q := range orch.queue.GetAll() {
		if q.Task.Type() == taskType {
			out = append(out, q)
		}
	}
	return out
}

func oneoffTestTask(taskType string, scope v1.Hook_Scope, name string, repo *v1.Repo, planID string, protoOp *v1.Operation, do func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error) *tasks.GenericOneoffTask {
	return &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: taskType, TaskScope: scope, TaskName: name, TaskRepo: repo, TaskPlanID: planID},
		RunAt:    time.Now(),
		ProtoOp:  protoOp,
		Do:       do,
	}
}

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

func newFlowTestOrch(t *testing.T, fakeRestic string, reg *types.HandlerRegistry, repo1 *v1.Repo, plan1 *v1.Plan) (*Orchestrator, *oplog.OpLog) {
	t.Helper()
	orch, opLog := newScopeTestOrch(t, repo1, plan1, reg)
	if fakeRestic != "" {
		orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})
	}
	return orch, opLog
}

func TestFlowScopeVsBackupScopeLifetimeAndIsolation(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, "")

	var mu sync.Mutex
	var events []string
	var flowExitVars tasks.HookVars

	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		name: "scoped",
		onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
			id := hk.GetActionCommand().GetCommand()
			mu.Lock()
			events = append(events, "enter:"+id)
			mu.Unlock()
			return func(_ context.Context, ev types.EdgeEvent) error {
				mu.Lock()
				events = append(events, "exit:"+id)
				if id == "flow" {
					flowExitVars = ev.Vars
				}
				mu.Unlock()
				return nil
			}, nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = nil
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}
	plan1.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_FLOW, "flow", v1.Hook_ON_ERROR_IGNORE),
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "backup", v1.Hook_ON_ERROR_IGNORE),
		cmdHook(v1.Hook_SCOPE_TASK_FORGET, "forget", v1.Hook_ON_ERROR_IGNORE),
	}

	orch, opLog := newFlowTestOrch(t, fakeRestic, reg, repo1, plan1)

	st, err := orch.CreateUnscheduledTask(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), st))

	assert.Equal(t, []string{
		"enter:flow",
		"enter:backup",
		"exit:backup",
		"enter:forget",
		"exit:forget",
		"exit:flow",
	}, events)

	assert.Empty(t, flowExitVars.SnapshotId)
	assert.Nil(t, flowExitVars.SnapshotStats)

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

func TestRunCommandTriggersFlowAndTaskHooks(t *testing.T) {
	t.Parallel()

	var seen []v1.Hook_Scope
	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			seen = append(seen, ev.Scope)
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_FLOW, "flow", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT),
		cmdHook(v1.Hook_SCOPE_TASK, "task", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT),
	}

	orch, _ := newFlowTestOrch(t, "", reg, repo1, nil)
	cmdTask := oneoffTestTask(
		tasks.TaskTypeRunCommand,
		v1.Hook_SCOPE_TASK,
		"run command",
		repo1,
		tasks.PlanForSystemTasks,
		&v1.Operation{Op: &v1.Operation_OperationRunCommand{OperationRunCommand: &v1.OperationRunCommand{Command: "version"}}},
		func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	)
	st, err := orch.CreateUnscheduledTask(cmdTask, time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), st))
	assert.Equal(t, []v1.Hook_Scope{v1.Hook_SCOPE_FLOW, v1.Hook_SCOPE_TASK, v1.Hook_SCOPE_TASK, v1.Hook_SCOPE_FLOW}, seen)
}

func TestFollowupRetryContinuesInFlowWithoutRetryingBackupAndStatsSharesFlowID(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, "")

	var mu sync.Mutex
	var forgetAttempts int
	var flowEdges []v1.Hook_Edge
	var backupRuns int

	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Scope == v1.Hook_SCOPE_TASK_FORGET && ev.Edge == v1.Hook_EDGE_ENTER {
				mu.Lock()
				forgetAttempts++
				attempt := forgetAttempts
				mu.Unlock()
				if attempt == 1 {
					return errors.New("transient forget hook failure")
				}
			}
			if ev.Scope == v1.Hook_SCOPE_TASK_BACKUP && ev.Edge == v1.Hook_EDGE_ENTER {
				mu.Lock()
				backupRuns++
				mu.Unlock()
			}
			if ev.Scope == v1.Hook_SCOPE_FLOW && ev.Edge != v1.Hook_EDGE_ENTER {
				mu.Lock()
				flowEdges = append(flowEdges, ev.Edge)
				mu.Unlock()
			}
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.ForgetPolicy = nil
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Schedule = &v1.Schedule{
		Schedule: &v1.Schedule_Cron{Cron: "0 0 * * *"},
		Clock:    v1.Schedule_CLOCK_LOCAL,
	}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}
	plan1.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "count-backup", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_ENTER),
		cmdHook(v1.Hook_SCOPE_TASK_FORGET, "retry-forget", v1.Hook_ON_ERROR_RETRY_1MINUTE, v1.Hook_EDGE_ENTER),
		cmdHook(v1.Hook_SCOPE_FLOW, "flow-exit", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_WARNING, v1.Hook_EDGE_EXIT_SUCCESS, v1.Hook_EDGE_EXIT),
	}

	orch, opLog := newFlowTestOrch(t, fakeRestic, reg, repo1, plan1)

	// Run step 0 (backup with warning) + forget (fails attempt 1 with retry).
	entry := queuedBackups(orch, plan1.Id)[0]
	orch.queue.Remove(entry)
	backupOpID := entry.Op.Id
	backupFlowID := entry.Op.FlowId

	err := orch.runJob(context.Background(), entry, true)
	var retryErr *tasks.TaskRetryError
	require.ErrorAs(t, err, &retryErr)
	require.True(t, orch.handleCompletion(context.Background(), entry, err))

	storedBackup, err := opLog.Get(backupOpID)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, storedBackup.Status)

	// Managed rescheduling stays held while the follow-up continuation retries.
	forgetQueued := queuedByType(orch, tasks.TaskTypeForget)
	require.Len(t, forgetQueued, 1)
	assert.Equal(t, tasks.TaskTypeForget, forgetQueued[0].Task.Type())
	assert.Equal(t, backupFlowID, forgetQueued[0].Op.FlowId)
	assert.Equal(t, tasks.TaskTypeBackup, forgetQueued[0].root().Task.Type())
	assert.Empty(t, queuedBackups(orch, plan1.Id), "next backup must not reschedule while follow-up is retrying")

	// PausePlan must NOT cancel the already-completed backup's retrying forget.
	_, err = orch.PausePlan(plan1.Id, time.Hour)
	require.NoError(t, err)
	forgetAfterPause := queuedByType(orch, tasks.TaskTypeForget)
	require.Len(t, forgetAfterPause, 1)
	assert.Equal(t, tasks.TaskTypeForget, forgetAfterPause[0].Task.Type())

	// Seed a prior warning on the continuation and resume attempt 2.
	resume := forgetAfterPause[0]
	orch.queue.Remove(resume)
	resume.flow.priorRes = tasks.ScopeResult{Status: tasks.ScopeStatusWarning, Warning: "backup warning"}
	resumeErr := orch.runJob(context.Background(), resume, true)
	require.NoError(t, resumeErr)
	require.False(t, orch.handleCompletion(context.Background(), resume, resumeErr))

	assert.Equal(t, 1, backupRuns, "backup must not re-run when resuming forget")
	assert.Equal(t, 2, forgetAttempts)
	assert.Contains(t, flowEdges, v1.Hook_EDGE_EXIT_WARNING, "prior warning must survive follow-up retry")
	assert.Len(t, queuedBackups(orch, plan1.Id), 1, "next backup schedules once flow finishes")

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

func TestCancelFollowupWaitsForFlowPreservesBackupAndSuppressesFlowError(t *testing.T) {
	t.Parallel()
	forgetStarted := make(chan struct{})

	var mu sync.Mutex
	var flowEdges []v1.Hook_Edge
	var step2Ran bool

	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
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
		cmdHook(v1.Hook_SCOPE_FLOW, "flow-alert", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT),
	}
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan1.Paths = []string{t.TempDir()}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}

	orch, opLog := newFlowTestOrch(t, "", reg, repo1, plan1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go orch.runLoop(ctx)

	forget := oneoffTestTask(tasks.TaskTypeForget, v1.Hook_SCOPE_TASK_FORGET, "forget", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}}, func(ctx context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
		close(forgetStarted)
		<-ctx.Done()
		return ctx.Err()
	})
	step2 := oneoffTestTask(tasks.TaskTypeStats, v1.Hook_SCOPE_TASK, "step2", repo1, tasks.PlanForSystemTasks, nil, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		step2Ran = true
		return nil
	})
	root := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "root", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
		_ = r.AddFlowStep(forget)
		return r.AddFlowStep(step2)
	})

	done := make(chan error, 1)
	backupOpID, err := orch.ScheduleTask(root, tasks.TaskPriorityInteractive, func(e error) {
		done <- e
	})
	require.NoError(t, err)

	select {
	case <-forgetStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("followup forget never started")
	}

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
	assert.False(t, step2Ran, "subsequent follow-up must not run after explicit follow-up cancellation")
	assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT}, flowEdges, "SCOPE_FLOW must not fire EDGE_EXIT_ERROR on follow-up cancel")
}

func TestDynamicFollowupStepsExecuteAndOplessHooksInheritFlowID(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var stepOrder []string
	var sawIndexErr bool

	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Scope == v1.Hook_SCOPE_TASK && ev.Edge == v1.Hook_EDGE_EXIT_ERROR {
				mu.Lock()
				sawIndexErr = true
				mu.Unlock()
			}
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_TASK, "alert", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
	}
	plan1 := makeTestPlan("plan1", repo1.Id)

	orch, opLog := newFlowTestOrch(t, "", reg, repo1, plan1)

	oplessFail := oneoffTestTask(tasks.TaskTypeIndexSnapshots, v1.Hook_SCOPE_TASK, "index", repo1, tasks.PlanForSystemTasks, nil, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		return errors.New("index boom")
	})
	rootFail := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "root-fail", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
		return r.AddFlowStep(oplessFail)
	})
	st, err := orch.CreateUnscheduledTask(rootFail, time.Now())
	require.NoError(t, err)
	require.Error(t, orch.RunTask(context.Background(), st))
	require.True(t, sawIndexErr)

	var hookFlowIDs []int64
	require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if rh := op.GetOperationRunHook(); rh != nil && rh.GetEdge() == v1.Hook_EDGE_EXIT_ERROR {
			hookFlowIDs = append(hookFlowIDs, op.FlowId)
		}
		return nil
	}))
	require.NotEmpty(t, hookFlowIDs)
	assert.Equal(t, st.Op.FlowId, hookFlowIDs[0])

	step2 := oneoffTestTask(tasks.TaskTypeStats, v1.Hook_SCOPE_TASK, "step2", repo1, tasks.PlanForSystemTasks, nil, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		stepOrder = append(stepOrder, "step2")
		return nil
	})
	step1 := oneoffTestTask(tasks.TaskTypeStats, v1.Hook_SCOPE_TASK, "step1", repo1, tasks.PlanForSystemTasks, nil, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
		stepOrder = append(stepOrder, "step1")
		return r.AddFlowStep(step2)
	})
	root := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "root", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
		stepOrder = append(stepOrder, "root")
		return r.AddFlowStep(step1)
	})
	rootSt, err := orch.CreateUnscheduledTask(root, time.Now())
	require.NoError(t, err)
	require.NoError(t, orch.RunTask(context.Background(), rootSt))
	assert.Equal(t, []string{"root", "step1", "step2"}, stepOrder)
}

func TestSuppressRetryOnCancelStripsTaskRetryError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	retryErr := &tasks.TaskRetryError{
		Err:     errors.New("transient hook error"),
		Backoff: func(int) time.Duration { return time.Minute },
	}
	got := suppressRetryOnCancel(ctx, retryErr, v1.OperationStatus_STATUS_USER_CANCELLED)
	require.Error(t, got)
	assert.True(t, errors.Is(got, tasks.TaskCancelledError{}))
	var matchedRetry *tasks.TaskRetryError
	assert.False(t, errors.As(got, &matchedRetry), "cancelled retry must not retain *TaskRetryError in error chain")

	plainErr := errors.New("boom")
	gotPlain := suppressRetryOnCancel(ctx, plainErr, v1.OperationStatus_STATUS_USER_CANCELLED)
	assert.True(t, errors.Is(gotPlain, tasks.TaskCancelledError{}))
	assert.True(t, errors.Is(gotPlain, plainErr), "non-retry errors must stay wrapped")

	gotSys := suppressRetryOnCancel(ctx, plainErr, v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
	var sysCancel tasks.TaskCancelledError
	require.ErrorAs(t, gotSys, &sysCancel)
	assert.True(t, sysCancel.System, "STATUS_SYSTEM_CANCELLED must preserve System=true")

	gotUpgrade := suppressRetryOnCancel(ctx, tasks.TaskCancelledError{System: false}, v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
	var upgraded tasks.TaskCancelledError
	require.ErrorAs(t, gotUpgrade, &upgraded)
	assert.True(t, upgraded.System, "STATUS_SYSTEM_CANCELLED must upgrade System=false")
}

func TestCancelQueuedFollowupRetryAndDiscardSemantics(t *testing.T) {
	t.Parallel()
	fakeRestic := writeFakeFlowRestic(t, "")

	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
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
	plan1.Schedule = &v1.Schedule{
		Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
		Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
	}
	plan1.Retention = &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}}
	plan1.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_TASK_FORGET, "retry-forget", v1.Hook_ON_ERROR_RETRY_10MINUTES, v1.Hook_EDGE_ENTER),
	}

	orch, opLog := newFlowTestOrch(t, fakeRestic, reg, repo1, plan1)
	fixedNow := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	orch.now = func() time.Time { return fixedNow }

	entry := queuedBackups(orch, plan1.Id)[0]
	orch.queue.Remove(entry)
	backupOpID := entry.Op.Id

	err := orch.runJob(context.Background(), entry, true)
	var retryErr *tasks.TaskRetryError
	require.ErrorAs(t, err, &retryErr)
	require.True(t, orch.handleCompletion(context.Background(), entry, err))

	forgets := queuedByType(orch, tasks.TaskTypeForget)
	require.Len(t, forgets, 1, "expected retrying forget entry in queue")
	forgetOpID := forgets[0].Op.Id
	require.Equal(t, tasks.TaskTypeForget, forgets[0].Task.Type())

	// CancelOperation on retrying follow-up must preserve backup SUCCESS and must
	// not shift next backup schedule by the 10-minute retry backoff.
	require.NoError(t, orch.CancelOperation(forgetOpID, v1.OperationStatus_STATUS_USER_CANCELLED))
	storedBackup, err := opLog.Get(backupOpID)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, storedBackup.Status)
	storedForget, err := opLog.Get(forgetOpID)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, storedForget.Status)
	nextBackups := queuedBackups(orch, plan1.Id)
	require.Len(t, nextBackups, 1)
	assert.True(t, nextBackups[0].RunAt.Before(fixedNow.Add(65*time.Minute)),
		"next backup RunAt=%v must not be shifted by follow-up retry backoff (now=%v)", nextBackups[0].RunAt, fixedNow)

	// discardJobsLocked on a managed retrying follow-up must mark STATUS_SYSTEM_CANCELLED
	// rather than deleting the op from OpLog.
	fakeForgetOp := &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          repo1.Id,
		RepoGuid:        repo1.Guid,
		PlanId:          plan1.Id,
		FlowId:          backupOpID,
		UnixTimeStartMs: fixedNow.UnixMilli(),
		Status:          v1.OperationStatus_STATUS_PENDING,
		Op:              &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}},
	}
	require.NoError(t, opLog.Add(fakeForgetOp))
	orch.mu.Lock()
	orch.discardJobsLocked([]discardedJob{{
		job: &jobHandle{
			ScheduledTask: tasks.ScheduledTask{Task: tasks.NewOneoffForgetTask(repo1, plan1.Id, backupOpID, fixedNow), Op: fakeForgetOp},
			slot:          &scheduleSlot{spec: managedTaskSpec{Key: managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: plan1.Id}}},
			flow:          &flowContinuation{root: tasks.ScheduledTask{Task: nextBackups[0].Task, Op: storedBackup}},
		},
		err: errors.New("config changed"),
	}})
	orch.mu.Unlock()

	discardedOp, err := opLog.Get(fakeForgetOp.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, discardedOp.Status)
}

func TestOplessRetryPreservesOrderAndFatalFlowTeardownStripsRetry(t *testing.T) {
	t.Parallel()
	var order []string
	var indexAttempts int

	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Scope == v1.Hook_SCOPE_TASK && ev.Edge == v1.Hook_EDGE_ENTER && ev.Vars.Task == "index" {
				indexAttempts++
				if indexAttempts == 1 {
					return errors.New("transient index error")
				}
			}
			return nil
		},
	})

	repo1 := makeTestRepo(t, "repo1")
	repo1.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_TASK, "retry-index", v1.Hook_ON_ERROR_RETRY_1MINUTE, v1.Hook_EDGE_ENTER),
	}
	plan1 := makeTestPlan("plan1", repo1.Id)
	orch, _ := newFlowTestOrch(t, "", reg, repo1, plan1)
	orch.queue.Reset()

	forget := oneoffTestTask(tasks.TaskTypeForget, v1.Hook_SCOPE_TASK_FORGET, "forget", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}}, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		order = append(order, "forget")
		return nil
	})
	index := oneoffTestTask(tasks.TaskTypeIndexSnapshots, v1.Hook_SCOPE_TASK, "index", repo1, tasks.PlanForSystemTasks, nil, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		order = append(order, "index")
		return nil
	})
	root := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "backup", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
		order = append(order, "backup")
		_ = r.AddFlowStep(index)
		return r.AddFlowStep(forget)
	})

	_, err := orch.ScheduleTask(root, tasks.TaskPriorityInteractive)
	require.NoError(t, err)
	dequeued := orch.queue.Dequeue(context.Background())
	runErr := orch.runJob(context.Background(), dequeued, true)
	var retryErr *tasks.TaskRetryError
	require.ErrorAs(t, runErr, &retryErr)
	require.Equal(t, []string{"backup"}, order, "forget must not run before op-less index succeeds")
	require.True(t, orch.handleCompletion(context.Background(), dequeued, runErr))

	retryJob := orch.queue.GetAll()[0]
	orch.queue.Remove(retryJob)
	require.Nil(t, retryJob.Op)
	require.NoError(t, orch.runJob(context.Background(), retryJob, true))
	require.False(t, orch.handleCompletion(context.Background(), retryJob, nil))
	assert.Equal(t, []string{"backup", "index", "forget"}, order)

	// Fatal SCOPE_FLOW teardown during both op-less and with-op retries strips
	// TaskRetryError cleanly (and never double-prepends stepErr on with-op ops).
	fatalReg := types.DefaultRegistry().Clone()
	fatalReg.Register(&recordingHandler{
		onEnter: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
			if ev.Scope == v1.Hook_SCOPE_FLOW {
				return func(context.Context, types.EdgeEvent) error { return errors.New("unmount boom") }, nil
			}
			return func(context.Context, types.EdgeEvent) error { return nil }, nil
		},
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Scope == v1.Hook_SCOPE_TASK && ev.Edge == v1.Hook_EDGE_ENTER && (ev.Vars.Task == "index2" || ev.Vars.Task == "backup3") {
				return errors.New("transient step error")
			}
			return nil
		},
	})
	plan2 := makeTestPlan("plan2", repo1.Id)
	plan2.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_FLOW, "flow-mount", v1.Hook_ON_ERROR_FATAL),
	}
	orch2, opLog2 := newFlowTestOrch(t, "", fatalReg, repo1, plan2)
	index2 := oneoffTestTask(tasks.TaskTypeIndexSnapshots, v1.Hook_SCOPE_TASK, "index2", repo1, tasks.PlanForSystemTasks, nil, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		return nil
	})
	root2Task := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "backup2", repo1, plan2.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
		return r.AddFlowStep(index2)
	})
	st2, err := orch2.CreateUnscheduledTask(root2Task, time.Now())
	require.NoError(t, err)
	job2 := &jobHandle{ScheduledTask: st2, cancel: orch2.cancels.NewToken()}
	job2.cancel.Bind(st2.Op.Id)
	err2 := orch2.runJob(context.Background(), job2, true)
	require.Error(t, err2)
	assert.Nil(t, job2.Op, "op-less followup must hit job.Op == nil guard")
	assert.False(t, errors.As(err2, &retryErr), "fatal SCOPE_FLOW teardown must strip TaskRetryError")
	assert.Contains(t, err2.Error(), "unmount boom")
	stored2, err := opLog2.Get(st2.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, stored2.Status)

	root3Task := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "backup3", repo1, plan2.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
		return nil
	})
	st3, err := orch2.CreateUnscheduledTask(root3Task, time.Now())
	require.NoError(t, err)
	job3 := &jobHandle{ScheduledTask: st3, cancel: orch2.cancels.NewToken()}
	job3.cancel.Bind(st3.Op.Id)
	err3 := orch2.runJob(context.Background(), job3, true)
	require.Error(t, err3)
	assert.False(t, errors.As(err3, &retryErr), "fatal SCOPE_FLOW teardown must strip TaskRetryError")
	assert.Contains(t, err3.Error(), "unmount boom")
	stored3, err := opLog2.Get(st3.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_ERROR, stored3.Status)
	assert.Equal(t, 1, strings.Count(stored3.DisplayMessage, "transient step error"), "stepErr must not be prepended twice: %q", stored3.DisplayMessage)
}

func TestFlowEdgeCasesAndPanicRecovery(t *testing.T) {
	t.Parallel()

	t.Run("terminal NeverScheduledTask followup does not rerun previous step", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _ := newFlowTestOrch(t, "", types.DefaultRegistry().Clone(), repo1, nil)
		var runs int
		never := &testTask{
			BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeStats, TaskScope: v1.Hook_SCOPE_TASK, TaskName: "never", TaskRepo: repo1, TaskPlanID: tasks.PlanForSystemTasks},
			onNext:   func(time.Time) *time.Time { return nil },
		}
		root := oneoffTestTask(tasks.TaskTypePrune, v1.Hook_SCOPE_TASK_PRUNE, "prune", repo1, tasks.PlanForSystemTasks, &v1.Operation{Op: &v1.Operation_OperationPrune{OperationPrune: &v1.OperationPrune{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
			runs++
			return r.AddFlowStep(never)
		})
		st, err := orch.CreateUnscheduledTask(root, time.Now())
		require.NoError(t, err)
		require.NoError(t, orch.RunTask(context.Background(), st))
		assert.Equal(t, 1, runs)
	})

	t.Run("fatal task exit hook blocks followups and logs task failed", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Scope == v1.Hook_SCOPE_TASK_BACKUP && ev.Edge == v1.Hook_EDGE_EXIT_SUCCESS {
					return errors.New("exit boom")
				}
				return nil
			},
		})
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		plan1.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "fatal-exit", v1.Hook_ON_ERROR_FATAL, v1.Hook_EDGE_EXIT_SUCCESS),
		}
		orch, opLog := newFlowTestOrch(t, "", reg, repo1, plan1)
		ls, err := logstore.NewLogStore(t.TempDir())
		require.NoError(t, err)
		t.Cleanup(func() { _ = ls.Close() })
		orch.logStore = ls

		var followupRan bool
		followup := oneoffTestTask(tasks.TaskTypeForget, v1.Hook_SCOPE_TASK_FORGET, "forget", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}}, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
			followupRan = true
			return nil
		})
		root := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "backup", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(_ context.Context, _ tasks.ScheduledTask, r tasks.TaskRunner) error {
			return r.AddFlowStep(followup)
		})
		st, err := orch.CreateUnscheduledTask(root, time.Now())
		require.NoError(t, err)
		require.Error(t, orch.RunTask(context.Background(), st))
		assert.False(t, followupRan)
		stored, err := opLog.Get(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, stored.Status)
		rc, err := ls.Open(stored.Logref)
		require.NoError(t, err)
		defer rc.Close()
		var buf [4096]byte
		n, _ := rc.Read(buf[:])
		assert.Contains(t, string(buf[:n]), "task failed")
	})

	t.Run("fatal Phase 2b exit observer rolls up to SCOPE_FLOW EDGE_EXIT_ERROR", func(t *testing.T) {
		t.Parallel()
		var flowEdges []v1.Hook_Edge
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Scope == v1.Hook_SCOPE_TASK_BACKUP && ev.Edge == v1.Hook_EDGE_EXIT_SUCCESS {
					return errors.New("observer boom")
				}
				if ev.Scope == v1.Hook_SCOPE_FLOW {
					flowEdges = append(flowEdges, ev.Edge)
				}
				return nil
			},
		})
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		plan1.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "fatal-obs", v1.Hook_ON_ERROR_FATAL, v1.Hook_EDGE_EXIT_SUCCESS),
			cmdHook(v1.Hook_SCOPE_FLOW, "flow-obs", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT_SUCCESS),
		}
		orch, _ := newFlowTestOrch(t, "", reg, repo1, plan1)
		root := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "backup", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil })
		st, err := orch.CreateUnscheduledTask(root, time.Now())
		require.NoError(t, err)
		require.Error(t, orch.RunTask(context.Background(), st))
		assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}, flowEdges)
	})

	t.Run("panic in task body fires EDGE_EXIT_ERROR and finalizes STATUS_ERROR", func(t *testing.T) {
		t.Parallel()
		var edges []v1.Hook_Edge
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				edges = append(edges, ev.Edge)
				return nil
			},
		})
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		plan1.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "watch", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT_SUCCESS),
		}
		orch, opLog := newFlowTestOrch(t, "", reg, repo1, plan1)
		root := oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "panic-task", repo1, plan1.Id, &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}, func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { panic("kaboom") })
		st, err := orch.CreateUnscheduledTask(root, time.Now())
		require.NoError(t, err)
		require.Panics(t, func() { _ = orch.RunTask(context.Background(), st) })
		assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}, edges)
		stored, err := opLog.Get(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, stored.Status)
	})

	t.Run("direct RunTask retryable hook finalizes STATUS_ERROR instead of STATUS_PENDING", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(context.Context, types.EdgeEvent, *v1.Hook) error { return errors.New("retryable") },
		})
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		plan1.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK, "retry-hook", v1.Hook_ON_ERROR_RETRY_1MINUTE, v1.Hook_EDGE_ENTER),
		}
		orch, opLog := newFlowTestOrch(t, "", reg, repo1, plan1)
		st, err := orch.CreateUnscheduledTask(tasks.NewOneoffRunCommandTask(repo1, plan1.Id, 0, time.Now(), "version"), time.Now())
		require.NoError(t, err)
		require.Error(t, orch.RunTask(context.Background(), st))
		stored, err := opLog.Get(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, stored.Status)
	})

	t.Run("unscoped task retry captures and resets originalOp", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, opLog := newFlowTestOrch(t, "", types.DefaultRegistry().Clone(), repo1, nil)
		orch.queue.Reset()
		attempts := 0
		task := oneoffTestTask(tasks.TaskTypeRunCommand, v1.Hook_SCOPE_UNSPECIFIED, "cmd", repo1, tasks.PlanForSystemTasks, &v1.Operation{DisplayMessage: "initial", Op: &v1.Operation_OperationRunCommand{OperationRunCommand: &v1.OperationRunCommand{Command: "version"}}}, func(_ context.Context, st tasks.ScheduledTask, _ tasks.TaskRunner) error {
			attempts++
			if attempts == 1 {
				st.Op.DisplayMessage = "attempt1 dirty"
				return &tasks.TaskRetryError{Err: errors.New("transient"), Backoff: func(int) time.Duration { return time.Millisecond }}
			}
			assert.Equal(t, "running after 1 retries", st.Op.DisplayMessage)
			return nil
		})
		st, err := orch.CreateUnscheduledTask(task, time.Now())
		require.NoError(t, err)
		job := &jobHandle{ScheduledTask: st, cancel: orch.cancels.NewToken()}
		job.cancel.Bind(st.Op.Id)

		err = orch.runJob(context.Background(), job, true)
		var retryErr *tasks.TaskRetryError
		require.ErrorAs(t, err, &retryErr)
		require.NotNil(t, job.originalOp)
		require.True(t, orch.handleCompletion(context.Background(), job, err))

		retryJob := orch.queue.Dequeue(context.Background())
		require.NoError(t, orch.runJob(context.Background(), retryJob, true))
		require.False(t, orch.handleCompletion(context.Background(), retryJob, nil))
		stored, err := opLog.Get(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, stored.Status)
	})
}

func TestStartTaskSessionPreCancelledSkipsOpLogAdd(t *testing.T) {
	t.Parallel()
	repo1 := makeTestRepo(t, "repo1")
	orch, opLog := newFlowTestOrch(t, "", types.DefaultRegistry().Clone(), repo1, nil)

	tok := orch.cancels.NewToken()
	tok.Cancel(v1.OperationStatus_STATUS_USER_CANCELLED)
	flowCtx, detach := tok.WithContext(context.Background())
	defer detach()

	st := tasks.ScheduledTask{
		Task: oneoffTestTask(tasks.TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, "pre-cancelled", repo1, "plan1", nil, nil),
		Op: &v1.Operation{
			InstanceId: "inst1",
			RepoId:     repo1.Id,
			PlanId:     "plan1",
			Op:         &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		},
	}

	sess, err := orch.startTaskSession(flowCtx, &st, 0, nil, tok)
	assert.Nil(t, sess)
	require.Error(t, err)
	assert.True(t, errors.Is(err, tasks.TaskCancelledError{}))
	assert.Equal(t, int64(0), st.Op.Id)

	var ops []*v1.Operation
	require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if op.GetOperationBackup() != nil {
			ops = append(ops, op)
		}
		return nil
	}))
	assert.Empty(t, ops)
}
