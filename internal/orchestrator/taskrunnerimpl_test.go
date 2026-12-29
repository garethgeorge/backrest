package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/hook"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type stubBackupPathResolver struct {
	paths    []string
	warnings []string
	err      error
}

func (s *stubBackupPathResolver) ResolveBackupPaths(_ context.Context, _ *v1.Plan) ([]string, []string, error) {
	return s.paths, s.warnings, s.err
}

func TestTaskRunnerImplOperationsAndFallbacks(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	makeCfg := func() *v1.Config {
		return proto.Clone(cfg).(*v1.Config)
	}

	t.Run("CreateOperation, GetOperation, UpdateOperation backfill InstanceId", func(t *testing.T) {
		t.Parallel()
		orch, _, _ := newTestOrchestratorWithOpLog(t, makeCfg())
		runner := newTaskRunnerImpl(orch, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), nil)

		opBlank := &v1.Operation{
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: 1000,
			Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		}
		opPreset := &v1.Operation{
			InstanceId:      "remote-inst",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: 2000,
			Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		}
		if err := runner.CreateOperation(opBlank, opPreset); err != nil {
			t.Fatalf("CreateOperation: %v", err)
		}
		if opBlank.InstanceId != "inst1" {
			t.Fatalf("opBlank.InstanceId = %q, want inst1", opBlank.InstanceId)
		}
		if opPreset.InstanceId != "remote-inst" {
			t.Fatalf("opPreset.InstanceId = %q, want remote-inst", opPreset.InstanceId)
		}

		got, err := runner.GetOperation(opBlank.Id)
		if err != nil || got.Id != opBlank.Id {
			t.Fatalf("GetOperation(%d) = (%+v, %v)", opBlank.Id, got, err)
		}

		got.InstanceId = ""
		got.Status = v1.OperationStatus_STATUS_SUCCESS
		if err := runner.UpdateOperation(got); err != nil {
			t.Fatalf("UpdateOperation: %v", err)
		}
		updated, err := runner.GetOperation(opBlank.Id)
		if err != nil {
			t.Fatalf("GetOperation after update: %v", err)
		}
		if updated.InstanceId != "inst1" || updated.Status != v1.OperationStatus_STATUS_SUCCESS {
			t.Fatalf("updated = (%q, %v), want (inst1, STATUS_SUCCESS)", updated.InstanceId, updated.Status)
		}
	})

	t.Run("LogrefWriter creates and persists log data", func(t *testing.T) {
		t.Parallel()
		orch, _, _ := newTestOrchestratorWithOpLog(t, makeCfg())
		ls, err := logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewLogStore: %v", err)
		}
		t.Cleanup(func() { _ = ls.Close() })
		orch.logStore = ls

		op := &v1.Operation{Id: 77}
		runner := newTaskRunnerImpl(orch, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), op)
		id, w, err := runner.LogrefWriter()
		if err != nil || id == "" {
			t.Fatalf("LogrefWriter = (%q, %v)", id, err)
		}
		if _, err := w.Write([]byte("check output")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		data, err := ls.Open(id)
		if err != nil {
			t.Fatalf("Open(%q): %v", id, err)
		}
		defer data.Close()
		buf := make([]byte, 32)
		n, _ := data.Read(buf)
		if string(buf[:n]) != "check output" {
			t.Fatalf("log content = %q, want %q", string(buf[:n]), "check output")
		}
	})

	t.Run("GetRepo falls back to task repo when removed from config", func(t *testing.T) {
		t.Parallel()
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1"})
		runner := newTaskRunnerImpl(orch, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), nil)

		got, err := runner.GetRepo(repo1.Id)
		if err != nil || got.Guid != repo1.Guid {
			t.Fatalf("GetRepo(%q) = (%+v, %v), want fallback repo", repo1.Id, got, err)
		}
		if _, err := runner.GetRepo("other-missing"); !errors.Is(err, ErrRepoNotFound) {
			t.Fatalf("GetRepo(other-missing) = %v, want ErrRepoNotFound", err)
		}
	})

	t.Run("ResolveBackupPaths uses WithBackupPathResolver when configured", func(t *testing.T) {
		t.Parallel()
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: makeCfg()}}
		customReg := types.DefaultRegistry().Clone()
		resolver := &stubBackupPathResolver{paths: []string{"/resolved"}, warnings: []string{"warn1"}}
		orch, err := NewOrchestrator("", cfgMgr, opLog, nil, WithBackupPathResolver(resolver), WithHookRegistry(customReg))
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}
		if orch.hookRegistry != customReg {
			t.Fatal("WithHookRegistry did not configure hookRegistry")
		}
		runner := newTaskRunnerImpl(orch, tasks.NewScheduledBackupTask(repo1, plan1), nil)
		paths, warnings, err := runner.ResolveBackupPaths(context.Background(), plan1)
		if err != nil || len(paths) != 1 || paths[0] != "/resolved" || len(warnings) != 1 || warnings[0] != "warn1" {
			t.Fatalf("ResolveBackupPaths = (%v, %v, %v)", paths, warnings, err)
		}
	})
}

func TestOrchestratorLookupsScrubAndRuntimeEvents(t *testing.T) {
	t.Parallel()

	t.Run("GetRepoByGUID found and not found", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}})

		got, err := orch.GetRepoByGUID(repo1.Guid)
		if err != nil || got.Id != repo1.Id {
			t.Fatalf("GetRepoByGUID = (%+v, %v), want %q", got, err, repo1.Id)
		}
		if _, err := orch.GetRepoByGUID(strings.Repeat("f", 64)); !errors.Is(err, ErrRepoNotFound) {
			t.Fatalf("GetRepoByGUID(missing) = %v, want ErrRepoNotFound", err)
		}
	})

	t.Run("scrubIncompleteOps deletes pending/cancelled/unknown and marks in-progress error", func(t *testing.T) {
		t.Parallel()
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		repo1 := makeTestRepo(t, "repo1")

		staleStatuses := []v1.OperationStatus{
			v1.OperationStatus_STATUS_PENDING,
			v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
			v1.OperationStatus_STATUS_USER_CANCELLED,
			v1.OperationStatus_STATUS_UNKNOWN,
		}
		var staleIDs []int64
		for _, st := range staleStatuses {
			op := &v1.Operation{
				InstanceId: "inst1", RepoId: repo1.Id, RepoGuid: repo1.Guid, PlanId: "plan1",
				Status: st, UnixTimeStartMs: 1000, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
			}
			if err := opLog.Add(op); err != nil {
				t.Fatal(err)
			}
			staleIDs = append(staleIDs, op.Id)
		}
		inProg := &v1.Operation{
			InstanceId: "inst1", RepoId: repo1.Id, RepoGuid: repo1.Guid, PlanId: "plan1",
			Status: v1.OperationStatus_STATUS_INPROGRESS, UnixTimeStartMs: 12345,
			Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}
		if err := opLog.Add(inProg); err != nil {
			t.Fatal(err)
		}

		incompleteRepos, hasEmptyGuidInitOp, err := scrubIncompleteOps(opLog)
		if err != nil {
			t.Fatalf("scrubIncompleteOps: %v", err)
		}
		if hasEmptyGuidInitOp {
			t.Fatal("hasEmptyGuidInitOp = true, want false")
		}
		if len(incompleteRepos) != 1 || incompleteRepos[0] != repo1.Id {
			t.Fatalf("incompleteRepos = %v, want [%s]", incompleteRepos, repo1.Id)
		}
		for _, id := range staleIDs {
			if _, err := opLog.Get(id); !errors.Is(err, oplog.ErrNotExist) {
				t.Fatalf("expected stale op %d deleted, got err=%v", id, err)
			}
		}
		gotInProg, err := opLog.Get(inProg.Id)
		if err != nil || gotInProg.Status != v1.OperationStatus_STATUS_ERROR || gotInProg.UnixTimeEndMs != 12345 {
			t.Fatalf("in-progress op after scrub = (%+v, %v)", gotInProg, err)
		}
	})

	t.Run("scheduleUnlockForRepos skips missing repo and schedules valid repo", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}})
		orch.queue.Reset()

		orch.scheduleUnlockForRepos([]string{"deleted-repo", repo1.Id})
		queued := orch.queue.GetAll()
		if len(queued) != 1 || queued[0].Task.RepoID() != repo1.Id {
			t.Fatalf("expected 1 unlock task for %q, got %+v", repo1.Id, queued)
		}
	})

	t.Run("applyConfig emits OnRuntimeStateChange when pruning paused plan", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		})
		if _, err := orch.PausePlan("plan1", time.Hour); err != nil {
			t.Fatalf("PausePlan: %v", err)
		}

		ch := orch.OnRuntimeStateChange.SubscribeWithCapacity(1)
		defer orch.OnRuntimeStateChange.Unsubscribe(ch)

		if err := orch.applyConfig(&v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}); err != nil {
			t.Fatalf("applyConfig: %v", err)
		}
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("expected OnRuntimeStateChange emission when paused plan removed")
		}
	})
}

type testHookHandler struct {
	fn         func(ctx context.Context, h *v1.Hook) error
	rollbackFn func(ctx context.Context, planID string, flowID int64) error
}

func (h *testHookHandler) Name() string             { return "test" }
func (h *testHookHandler) ActionType() reflect.Type { return reflect.TypeOf(&v1.Hook_ActionCommand{}) }
func (h *testHookHandler) Execute(ctx context.Context, hk *v1.Hook, _ interface{}, _ *zap.Logger, _ v1.Hook_Condition) error {
	return h.fn(ctx, hk)
}
func (h *testHookHandler) RollbackFlow(ctx context.Context, planID string, flowID int64) error {
	if h.rollbackFn != nil {
		return h.rollbackFn(ctx, planID, flowID)
	}
	return nil
}

func TestExecuteHooksCancellation(t *testing.T) {
	t.Parallel()

	countHookOps := func(t *testing.T, opLog *oplog.OpLog) int {
		t.Helper()
		var n int
		if err := opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationRunHook() != nil {
				n++
			}
			return nil
		}); err != nil {
			t.Fatalf("opLog.Query: %v", err)
		}
		return n
	}

	findRunningHookOpID := func(t *testing.T, opLog *oplog.OpLog) int64 {
		t.Helper()
		var id int64
		if err := opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationRunHook() != nil {
				id = op.GetId()
			}
			return nil
		}); err != nil {
			t.Fatalf("opLog.Query: %v", err)
		}
		if id == 0 {
			t.Fatal("expected persisted OperationRunHook in oplog")
		}
		return id
	}

	newHookOrch := func(t *testing.T, hooks []*v1.Hook, fn func(ctx context.Context, h *v1.Hook) error) (*Orchestrator, *oplog.OpLog, *v1.Repo, *v1.Plan) {
		t.Helper()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		plan1.Hooks = hooks
		cfg := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		reg := types.DefaultRegistry().Clone()
		reg.RegisterHandler(&testHookHandler{fn: fn})
		cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
		orch, err := NewOrchestrator("", cfgMgr, opLog, nil, WithHookRegistry(reg))
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}
		return orch, opLog, repo1, plan1
	}

	makeStartHooks := func(firstPolicy v1.Hook_OnError) []*v1.Hook {
		return []*v1.Hook{
			{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				OnError:    firstPolicy,
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "hook1"}},
			},
			{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				OnError:    v1.Hook_ON_ERROR_IGNORE,
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "hook2"}},
			},
		}
	}

	t.Run("parent ctx cancelled during first hook stops remaining hooks", func(t *testing.T) {
		t.Parallel()
		policies := []v1.Hook_OnError{
			v1.Hook_ON_ERROR_IGNORE,
			v1.Hook_ON_ERROR_FATAL,
			v1.Hook_ON_ERROR_CANCEL,
			v1.Hook_ON_ERROR_RETRY_1MINUTE,
		}
		for _, policy := range policies {
			t.Run(policy.String(), func(t *testing.T) {
				t.Parallel()
				started := make(chan struct{})
				var calls atomic.Int32
				orch, opLog, repo1, plan1 := newHookOrch(t, makeStartHooks(policy), func(ctx context.Context, _ *v1.Hook) error {
					if calls.Add(1) == 1 {
						close(started)
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				})

				parentCtx, parentCancel := context.WithCancel(context.Background())
				defer parentCancel()

				runner := newTaskRunnerImpl(orch, tasks.NewScheduledBackupTask(repo1, plan1), &v1.Operation{Id: 10, FlowId: 10})
				done := make(chan error, 1)
				go func() {
					done <- runner.ExecuteHooks(parentCtx, []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, tasks.HookVars{})
				}()

				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for hook 1 to start")
				}
				parentCancel()

				var execErr error
				select {
				case execErr = <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for ExecuteHooks")
				}

				if !errors.Is(execErr, context.Canceled) {
					t.Fatalf("ExecuteHooks error = %v, want wrapping context.Canceled", execErr)
				}
				if errors.Is(execErr, tasks.TaskCancelledError{}) {
					t.Fatalf("parent cancellation must not be misclassified as TaskCancelledError: %v", execErr)
				}
				var retryErr *tasks.TaskRetryError
				if errors.As(execErr, &retryErr) {
					t.Fatalf("parent cancellation must never return TaskRetryError: %v", execErr)
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("hook calls = %d, want 1 (second hook must not run)", got)
				}
				if got := countHookOps(t, opLog); got != 1 {
					t.Fatalf("hook oplog entries = %d, want 1", got)
				}
			})
		}
	})

	t.Run("pre-cancelled parent ctx skips creating hook ops when hooks match and returns nil when none match", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			events      []v1.Hook_Condition
			wantErr     error
			wantHookOps int
		}{
			{
				name:        "matching hooks aborted before creating oplog entries",
				events:      []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				wantErr:     context.Canceled,
				wantHookOps: 0,
			},
			{
				name:        "no matching hooks returns nil",
				events:      []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
				wantErr:     nil,
				wantHookOps: 0,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var calls atomic.Int32
				orch, opLog, repo1, plan1 := newHookOrch(t, makeStartHooks(v1.Hook_ON_ERROR_FATAL), func(ctx context.Context, _ *v1.Hook) error {
					calls.Add(1)
					return nil
				})

				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				runner := newTaskRunnerImpl(orch, tasks.NewScheduledBackupTask(repo1, plan1), &v1.Operation{Id: 11, FlowId: 11})
				err := runner.ExecuteHooks(ctx, tc.events, tasks.HookVars{})
				if tc.wantErr == nil {
					if err != nil {
						t.Fatalf("ExecuteHooks error = %v, want nil", err)
					}
				} else if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ExecuteHooks error = %v, want %v", err, tc.wantErr)
				}
				if calls.Load() != 0 {
					t.Fatalf("expected 0 hook calls, got %d", calls.Load())
				}
				if got := countHookOps(t, opLog); got != tc.wantHookOps {
					t.Fatalf("hook oplog entries = %d, want %d", got, tc.wantHookOps)
				}
			})
		}
	})

	t.Run("direct CancelOperation on running hook honors OnError policy", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name           string
			policy         v1.Hook_OnError
			wantCalls      int32
			wantErrNil     bool
			wantFatal      bool
			wantTaskCancel bool
		}{
			{
				name:           "ON_ERROR_FATAL halts with HookErrorFatal",
				policy:         v1.Hook_ON_ERROR_FATAL,
				wantCalls:      1,
				wantFatal:      true,
			},
			{
				name:           "ON_ERROR_CANCEL halts with TaskCancelledError",
				policy:         v1.Hook_ON_ERROR_CANCEL,
				wantCalls:      1,
				wantTaskCancel: true,
			},
			{
				name:           "ON_ERROR_RETRY_1MINUTE downgrades to TaskCancelledError",
				policy:         v1.Hook_ON_ERROR_RETRY_1MINUTE,
				wantCalls:      1,
				wantTaskCancel: true,
			},
			{
				name:       "ON_ERROR_IGNORE continues to second hook and returns nil",
				policy:     v1.Hook_ON_ERROR_IGNORE,
				wantCalls:  2,
				wantErrNil: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				started := make(chan struct{})
				var calls atomic.Int32
				orch, opLog, repo1, plan1 := newHookOrch(t, makeStartHooks(tc.policy), func(ctx context.Context, _ *v1.Hook) error {
					if calls.Add(1) == 1 {
						close(started)
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				})

				runner := newTaskRunnerImpl(orch, tasks.NewScheduledBackupTask(repo1, plan1), &v1.Operation{Id: 12, FlowId: 12})
				done := make(chan error, 1)
				go func() {
					done <- runner.ExecuteHooks(context.Background(), []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, tasks.HookVars{})
				}()

				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for hook 1 to start")
				}

				hookOpID := findRunningHookOpID(t, opLog)
				if err := orch.CancelOperation(hookOpID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
					t.Fatalf("CancelOperation(%d): %v", hookOpID, err)
				}

				var execErr error
				select {
				case execErr = <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for ExecuteHooks")
				}

				if tc.wantErrNil {
					if execErr != nil {
						t.Fatalf("ExecuteHooks error = %v, want nil", execErr)
					}
				} else if execErr == nil {
					t.Fatal("ExecuteHooks error = nil, want halting error")
				}

				var retryErr *tasks.TaskRetryError
				if errors.As(execErr, &retryErr) {
					t.Fatalf("directly cancelled hook must never return TaskRetryError: %v", execErr)
				}
				var fatalErr *hook.HookErrorFatal
				if got := errors.As(execErr, &fatalErr); got != tc.wantFatal {
					t.Fatalf("errors.As(HookErrorFatal) = %v, want %v (err=%v)", got, tc.wantFatal, execErr)
				}
				if got := errors.Is(execErr, tasks.TaskCancelledError{}); got != tc.wantTaskCancel {
					t.Fatalf("errors.Is(TaskCancelledError) = %v, want %v (err=%v)", got, tc.wantTaskCancel, execErr)
				}
				if got := calls.Load(); got != tc.wantCalls {
					t.Fatalf("hook calls = %d, want %d", got, tc.wantCalls)
				}
			})
		}
	})

	t.Run("nil config returns error instead of panicking", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		bare := &Orchestrator{}
		runner := newTaskRunnerImpl(bare, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), nil)
		if err := runner.ExecuteHooks(context.Background(), []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_ERROR}, tasks.HookVars{}); err == nil {
			t.Fatal("expected error from ExecuteHooks when config is nil")
		}
	})

	t.Run("mid-SNAPSHOT_START failure triggers RollbackFlow", func(t *testing.T) {
		t.Parallel()
		var calls, rollbacks atomic.Int32
		var gotPlan string
		var gotFlow int64
		hooks := makeStartHooks(v1.Hook_ON_ERROR_FATAL)
		hooks[1].OnError = v1.Hook_ON_ERROR_FATAL
		orch, _, repo1, plan1 := newHookOrch(t, hooks, nil)
		orch.hookRegistry.RegisterHandler(&testHookHandler{
			fn: func(context.Context, *v1.Hook) error {
				if calls.Add(1) == 2 {
					return errors.New("boom")
				}
				return nil
			},
			rollbackFn: func(_ context.Context, p string, f int64) error { gotPlan, gotFlow = p, f; rollbacks.Add(1); return nil },
		})
		runner := newTaskRunnerImpl(orch, tasks.NewScheduledBackupTask(repo1, plan1), &v1.Operation{Id: 20, FlowId: 99})
		if err := runner.ExecuteHooks(context.Background(), []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, tasks.HookVars{}); err == nil {
			t.Fatal("expected error from failing start hook")
		}
		if calls.Load() != 2 || rollbacks.Load() != 1 || gotPlan != plan1.Id || gotFlow != 99 {
			t.Fatalf("got (%d,%d,%q,%d), want (2,1,%q,99)", calls.Load(), rollbacks.Load(), gotPlan, gotFlow, plan1.Id)
		}
	})
}

func TestLockedScheduleContext(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("reads config, repo fallback, plan, pause, and oplog under held o.mu", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		removedRepo := makeTestRepo(t, "removed-repo")
		plan1 := makeTestPlan("plan1", repo1.Id)
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		})
		orch.now = func() time.Time { return fixedNow }
		if _, err := orch.PausePlan("plan1", 2*time.Hour); err != nil {
			t.Fatalf("PausePlan: %v", err)
		}
		if err := opLog.Add(&v1.Operation{
			InstanceId:      "inst1",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          plan1.Id,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: fixedNow.UnixMilli(),
			Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}); err != nil {
			t.Fatalf("opLog.Add: %v", err)
		}

		orch.mu.Lock()
		defer orch.mu.Unlock()

		sctx := lockedScheduleContext{o: orch, t: tasks.NewCheckTask(removedRepo, tasks.PlanForSystemTasks, true)}
		if got := sctx.InstanceID(); got != "inst1" {
			t.Fatalf("InstanceID() = %q, want inst1", got)
		}
		if got, err := sctx.GetRepo(repo1.Id); err != nil || got.Guid != repo1.Guid {
			t.Fatalf("GetRepo(%q) = (%+v, %v)", repo1.Id, got, err)
		}
		if got, err := sctx.GetRepo(removedRepo.Id); err != nil || got.Guid != removedRepo.Guid {
			t.Fatalf("GetRepo fallback(%q) = (%+v, %v)", removedRepo.Id, got, err)
		}
		if _, err := sctx.GetRepo("unknown"); !errors.Is(err, ErrRepoNotFound) {
			t.Fatalf("GetRepo(unknown) err = %v, want ErrRepoNotFound", err)
		}
		if got, err := sctx.GetPlan(plan1.Id); err != nil || got.Id != plan1.Id {
			t.Fatalf("GetPlan(%q) = (%+v, %v)", plan1.Id, got, err)
		}
		if _, err := sctx.GetPlan("unknown"); !errors.Is(err, ErrPlanNotFound) {
			t.Fatalf("GetPlan(unknown) err = %v, want ErrPlanNotFound", err)
		}
		if got := sctx.PlanPausedUntil(plan1.Id); !got.Equal(fixedNow.Add(2 * time.Hour)) {
			t.Fatalf("PlanPausedUntil = %v, want %v", got, fixedNow.Add(2*time.Hour))
		}
		var queried int
		if err := sctx.QueryOperations(oplog.SelectAll, func(*v1.Operation) error {
			queried++
			return nil
		}); err != nil || queried == 0 {
			t.Fatalf("QueryOperations = (%d ops, %v), want >=1", queried, err)
		}
	})

	t.Run("nil config and nil OpLog degrade cleanly without panicking", func(t *testing.T) {
		t.Parallel()
		bare := &Orchestrator{}
		bare.mu.Lock()
		defer bare.mu.Unlock()

		sctx := lockedScheduleContext{o: bare, t: tasks.NewCollectGarbageTask(nil)}
		if got := sctx.InstanceID(); got != "" {
			t.Fatalf("InstanceID() = %q, want empty", got)
		}
		if err := sctx.QueryOperations(oplog.SelectAll, func(*v1.Operation) error {
			t.Fatal("callback should not be invoked when OpLog is nil")
			return nil
		}); err != nil {
			t.Fatalf("QueryOperations(nil OpLog) = %v, want nil", err)
		}
	})
}
