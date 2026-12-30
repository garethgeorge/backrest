package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/hook"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingDualHandler struct {
	name    string
	onEnter func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) (string, error)
	onExit  func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook, state string) error
	onExec  func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) error
}

func (h *recordingDualHandler) Name() string                       { return h.name }
func (h *recordingDualHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionCommand{}) }
func (h *recordingDualHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *recordingDualHandler) Enter(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook) (string, error) {
	return h.onEnter(ctx, ev, hk)
}
func (h *recordingDualHandler) Exit(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook, st string) error {
	return h.onExit(ctx, ev, hk, st)
}
func (h *recordingDualHandler) Execute(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook) error {
	if h.onExec != nil {
		return h.onExec(ctx, ev, hk)
	}
	return nil
}

type recordingLiveScopedHandler struct {
	onEnter func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) (string, error)
	onExit  func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook, state string) error
}

func (h *recordingLiveScopedHandler) Name() string                       { return "background_command" }
func (h *recordingLiveScopedHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}) }
func (h *recordingLiveScopedHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *recordingLiveScopedHandler) KeepOpOpenUntilExit() bool          { return true }
func (h *recordingLiveScopedHandler) Enter(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook) (string, error) {
	return h.onEnter(ctx, ev, hk)
}
func (h *recordingLiveScopedHandler) Exit(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook, st string) error {
	return h.onExit(ctx, ev, hk, st)
}

type recordingScopedHandler struct {
	name    string
	onEnter func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) (string, error)
	onExit  func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook, state string) error
}

func (h *recordingScopedHandler) Name() string                       { return h.name }
func (h *recordingScopedHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionCommand{}) }
func (h *recordingScopedHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *recordingScopedHandler) Enter(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook) (string, error) {
	return h.onEnter(ctx, ev, hk)
}
func (h *recordingScopedHandler) Exit(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook, st string) error {
	return h.onExit(ctx, ev, hk, st)
}

type recordingStatelessHandler struct {
	name string
	fn   func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) error
}

func (h *recordingStatelessHandler) Name() string                       { return h.name }
func (h *recordingStatelessHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionCommand{}) }
func (h *recordingStatelessHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *recordingStatelessHandler) Execute(ctx context.Context, ev types.EdgeEvent, hk *v1.Hook) error {
	return h.fn(ctx, ev, hk)
}

func newScopeTestOrch(t *testing.T, repo *v1.Repo, plan *v1.Plan, reg *types.HandlerRegistry) (*Orchestrator, *oplog.OpLog) {
	t.Helper()
	plans := []*v1.Plan{}
	if plan != nil {
		plans = append(plans, plan)
	}
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos:    []*v1.Repo{repo},
		Plans:    plans,
	}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	require.NoError(t, err)
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator("", cfgMgr, opLog, nil, WithHookRegistry(reg))
	require.NoError(t, err)
	return orch, opLog
}

func TestScopeStackPartialEnterLIFOUnwind(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		secondOnError v1.Hook_OnError
		wantExitEdges []v1.Hook_Edge
		wantFatal     bool
		wantCancel    bool
	}{
		{
			name:          "ON_ERROR_FATAL unwinds LIFO and fires EDGE_EXIT_ERROR only",
			secondOnError: v1.Hook_ON_ERROR_FATAL,
			wantExitEdges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR},
			wantFatal:     true,
		},
		{
			name:          "ON_ERROR_CANCEL unwinds LIFO and fires neither EDGE_EXIT_ERROR nor EDGE_EXIT",
			secondOnError: v1.Hook_ON_ERROR_CANCEL,
			wantExitEdges: nil,
			wantCancel:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var seq []string
			var statelessExitEdges []v1.Hook_Edge

			reg := types.DefaultRegistry().Clone()
			types.RegisterDual(reg, &recordingDualHandler{
				name: "cmd",
				onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (string, error) {
					id := hk.GetActionCommand().GetCommand()
					mu.Lock()
					seq = append(seq, "enter:"+id)
					mu.Unlock()
					if id == "fail" {
						return "", errors.New("enter failed")
					}
					return id, nil
				},
				onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, id string) error {
					mu.Lock()
					seq = append(seq, "exit:"+id)
					mu.Unlock()
					return nil
				},
				onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
					mu.Lock()
					statelessExitEdges = append(statelessExitEdges, ev.Edge)
					mu.Unlock()
					return nil
				},
			})

			repo := makeTestRepo(t, "repo1")
			plan := makeTestPlan("plan1", repo.Id)
			plan.Hooks = []*v1.Hook{
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "h1"}},
				},
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "h2"}},
				},
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
					OnError:  tc.secondOnError,
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "fail"}},
				},
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "on-err"}},
				},
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}}},
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "on-exit"}},
				},
			}

			orch, _ := newScopeTestOrch(t, repo, plan, reg)
			stack := newScopeStack(orch, context.Background())
			frame, err := stack.Push(context.Background(), scopeSpec{
				Scope:        v1.Hook_SCOPE_TASK_BACKUP,
				TaskName:     "backup",
				RepoID:       repo.Id,
				FallbackRepo: repo,
				PlanID:       plan.Id,
			})
			assert.Nil(t, frame)
			require.Error(t, err)
			assert.Empty(t, stack.frames)
			assert.Equal(t, []string{"enter:h1", "enter:h2", "enter:fail", "exit:h2", "exit:h1"}, seq)
			assert.Equal(t, tc.wantExitEdges, statelessExitEdges)

			var fatalErr *hook.HookErrorFatal
			assert.Equal(t, tc.wantFatal, errors.As(err, &fatalErr))
			assert.Equal(t, tc.wantCancel, errors.Is(err, tasks.TaskCancelledError{}))
		})
	}
}

func TestScopeFramePopIdempotentAndResilientUnwind(t *testing.T) {
	t.Parallel()

	var exitOrder []string
	var exitCtxErrs []error
	var seenErrMsg string
	reg := types.DefaultRegistry().Clone()
	types.RegisterDual(reg, &recordingDualHandler{
		name: "cmd",
		onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (string, error) {
			return hk.GetActionCommand().GetCommand(), nil
		},
		onExit: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook, id string) error {
			exitOrder = append(exitOrder, id)
			exitCtxErrs = append(exitCtxErrs, ctx.Err())
			if id == "second" {
				return errors.New("teardown boom")
			}
			return nil
		},
		onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
			if ev.Edge == v1.Hook_EDGE_EXIT_ERROR {
				seenErrMsg = ev.Vars.Error
			}
			return nil
		},
	})

	repo := makeTestRepo(t, "repo1")
	plan := makeTestPlan("plan1", repo.Id)
	plan.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "first"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
			OnError:  v1.Hook_ON_ERROR_RETRY_1MINUTE,
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "second"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "alert"}},
		},
	}

	orch, _ := newScopeTestOrch(t, repo, plan, reg)
	stack := newScopeStack(orch, context.Background())
	frame, err := stack.Push(context.Background(), scopeSpec{
		Scope:        v1.Hook_SCOPE_TASK_BACKUP,
		TaskName:     "backup",
		RepoID:       repo.Id,
		FallbackRepo: repo,
		PlanID:       plan.Id,
	})
	require.NoError(t, err)

	// Cancel parent context before Pop; Phase 2a unwind must still run both hooks with non-cancelled ctx.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	popErr := frame.Pop(cancelledCtx, tasks.ScopeResult{Status: tasks.ScopeStatusSuccess})
	require.ErrorContains(t, popErr, "teardown boom")
	var retryErr *tasks.TaskRetryError
	assert.False(t, errors.As(popErr, &retryErr), "exit hook retry policy must be stripped")
	assert.Equal(t, []string{"second", "first"}, exitOrder)
	assert.Equal(t, []error{nil, nil}, exitCtxErrs)
	assert.Contains(t, seenErrMsg, "teardown boom", "Phase 2b EDGE_EXIT_ERROR must observe Phase 2a teardown failure")

	// Second Pop is a complete no-op.
	assert.NoError(t, frame.Pop(cancelledCtx, tasks.ScopeResult{Status: tasks.ScopeStatusError}))
	assert.Equal(t, []string{"second", "first"}, exitOrder)
}

func TestScopeStackDeadlineVsCancelExitEdges(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		makeCtx   func() (context.Context, context.CancelFunc)
		err       error
		wantEdges []v1.Hook_Edge
	}{
		{
			name: "deadline exceeded fires EDGE_EXIT_ERROR and EDGE_EXIT",
			makeCtx: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			},
			err:       context.DeadlineExceeded,
			wantEdges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT},
		},
		{
			name: "context cancelled suppresses EDGE_EXIT_ERROR and runs EDGE_EXIT with active ctx",
			makeCtx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			err:       context.Canceled,
			wantEdges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotEdges []v1.Hook_Edge
			var gotCtxErr error
			reg := types.DefaultRegistry().Clone()
			reg.RegisterHandler(&recordingStatelessHandler{
				name: "cmd",
				fn: func(ctx context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
					gotEdges = append(gotEdges, ev.Edge)
					if ev.Edge == v1.Hook_EDGE_EXIT {
						gotCtxErr = ctx.Err()
					}
					return nil
				},
			})

			repo := makeTestRepo(t, "repo1")
			plan := makeTestPlan("plan1", repo.Id)
			plan.Hooks = []*v1.Hook{
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_CHECK, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "err"}},
				},
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_CHECK, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}}},
					Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "exit"}},
				},
			}

			orch, _ := newScopeTestOrch(t, repo, plan, reg)
			stack := newScopeStack(orch, context.Background())
			frame, err := stack.Push(context.Background(), scopeSpec{
				Scope:        v1.Hook_SCOPE_TASK_CHECK,
				TaskName:     "check",
				RepoID:       repo.Id,
				FallbackRepo: repo,
				PlanID:       plan.Id,
			})
			require.NoError(t, err)

			popCtx, cancel := tc.makeCtx()
			defer cancel()
			require.NoError(t, frame.Pop(popCtx, tasks.ScopeResult{Err: tc.err}))
			assert.Equal(t, tc.wantEdges, gotEdges)
			if tc.err == context.Canceled {
				assert.NoError(t, gotCtxErr)
			}
		})
	}
}

func TestScopeStackPushDeadlineAndTeardownReplacesCancelErr(t *testing.T) {
	t.Parallel()

	t.Run("pre-expired deadline on Push still fires EDGE_EXIT_ERROR", func(t *testing.T) {
		t.Parallel()
		var gotEdges []v1.Hook_Edge
		reg := types.DefaultRegistry().Clone()
		reg.RegisterHandler(&recordingStatelessHandler{
			name: "cmd",
			fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				gotEdges = append(gotEdges, ev.Edge)
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_CHECK, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "h"}},
			},
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()

		_, err := stack.Push(ctx, scopeSpec{Scope: v1.Hook_SCOPE_TASK_CHECK, TaskName: "check", RepoID: repo.Id, FallbackRepo: repo, PlanID: plan.Id})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}, gotEdges)
	})

	t.Run("Phase 2a teardown error replaces stale context.Canceled", func(t *testing.T) {
		t.Parallel()
		var seenErr string
		reg := types.DefaultRegistry().Clone()
		types.RegisterDual(reg, &recordingDualHandler{
			name: "cmd",
			onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "x", nil
			},
			onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				return errors.New("unmount busy")
			},
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Edge == v1.Hook_EDGE_EXIT_ERROR {
					seenErr = ev.Vars.Error
				}
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				OnError:  v1.Hook_ON_ERROR_FATAL,
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "mount"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "alert"}},
			},
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		frame, err := stack.Push(context.Background(), scopeSpec{Scope: v1.Hook_SCOPE_TASK_BACKUP, TaskName: "backup", RepoID: repo.Id, FallbackRepo: repo, PlanID: plan.Id})
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorContains(t, frame.Pop(ctx, tasks.ScopeResult{Status: tasks.ScopeStatusCancelled, Err: context.Canceled}), "unmount busy")
		assert.Contains(t, seenErr, "unmount busy")
	})
}

func TestScopeStackLiveLogBackgroundCommand(t *testing.T) {
	t.Parallel()

	collectHookOps := func(t *testing.T, opLog *oplog.OpLog) []*v1.Operation {
		t.Helper()
		var ops []*v1.Operation
		require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationRunHook() != nil {
				ops = append(ops, op)
			}
			return nil
		}))
		return ops
	}

	t.Run("keeps single OperationRunHook INPROGRESS until Pop succeeds", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		types.RegisterStateful(reg, &recordingLiveScopedHandler{
			onEnter: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) (string, error) {
				assert.NotNil(t, ev.LiveCtx)
				return "bg-1", nil
			},
			onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, st string) error {
				assert.Equal(t, "bg-1", st)
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "serve"}},
			},
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		frame, err := stack.Push(context.Background(), scopeSpec{Scope: v1.Hook_SCOPE_FLOW, TaskName: "backup", RepoID: repo.Id, FallbackRepo: repo, PlanID: plan.Id})
		require.NoError(t, err)

		ops := collectHookOps(t, opLog)
		require.Len(t, ops, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_INPROGRESS, ops[0].Status)

		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		opsAfter := collectHookOps(t, opLog)
		require.Len(t, opsAfter, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, opsAfter[0].Status)
	})

	t.Run("marks single OperationRunHook ERROR on Enter failure or Exit crash", func(t *testing.T) {
		t.Parallel()
		for _, failOnEnter := range []bool{true, false} {
			reg := types.DefaultRegistry().Clone()
			types.RegisterStateful(reg, &recordingLiveScopedHandler{
				onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
					if failOnEnter {
						return "", errors.New("ready failed")
					}
					return "bg-err", nil
				},
				onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
					return errors.New("crashed mid-scope")
				},
			})
			repo := makeTestRepo(t, "repo1")
			plan := makeTestPlan("plan1", repo.Id)
			plan.Hooks = []*v1.Hook{
				{
					Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
					OnError:  v1.Hook_ON_ERROR_FATAL,
					Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "serve"}},
				},
			}
			orch, opLog := newScopeTestOrch(t, repo, plan, reg)
			stack := newScopeStack(orch, context.Background())
			frame, err := stack.Push(context.Background(), scopeSpec{Scope: v1.Hook_SCOPE_FLOW, TaskName: "backup", RepoID: repo.Id, FallbackRepo: repo, PlanID: plan.Id})
			if failOnEnter {
				require.ErrorContains(t, err, "ready failed")
				assert.Nil(t, frame)
			} else {
				require.NoError(t, err)
				require.ErrorContains(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}), "crashed mid-scope")
			}
			ops := collectHookOps(t, opLog)
			require.Len(t, ops, 1)
			assert.Equal(t, v1.OperationStatus_STATUS_ERROR, ops[0].Status)
		}
	})

	t.Run("mid-scope CancelOperation marks live OperationRunHook USER_CANCELLED", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		types.RegisterStateful(reg, &recordingLiveScopedHandler{
			onEnter: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "bg-cancel", nil
			},
			onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "serve"}},
			},
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		frame, err := stack.Push(context.Background(), scopeSpec{Scope: v1.Hook_SCOPE_FLOW, TaskName: "backup", RepoID: repo.Id, FallbackRepo: repo, PlanID: plan.Id})
		require.NoError(t, err)

		ops := collectHookOps(t, opLog)
		require.Len(t, ops, 1)
		require.NoError(t, orch.CancelOperation(ops[0].Id, v1.OperationStatus_STATUS_USER_CANCELLED))
		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))

		opsAfter := collectHookOps(t, opLog)
		require.Len(t, opsAfter, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, opsAfter[0].Status)
	})
}

func TestScopeStackBracketHealthchecks(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	repo := makeTestRepo(t, "repo1")
	plan := makeTestPlan("plan1", repo.Id)
	plan.Hooks = []*v1.Hook{
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
			Action:   &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/hc"}},
		},
	}
	orch, _ := newScopeTestOrch(t, repo, plan, types.DefaultRegistry().Clone())

	for _, tc := range []struct {
		name string
		res  tasks.ScopeResult
		want []string
	}{
		{"success", tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}, []string{"/hc/start", "/hc"}},
		{"warning", tasks.ScopeResult{Status: tasks.ScopeStatusWarning, Warning: "warn"}, []string{"/hc/start", "/hc"}},
		{"error", tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: errors.New("boom")}, []string{"/hc/start", "/hc/fail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			paths = nil
			mu.Unlock()
			stack := newScopeStack(orch, context.Background())
			frame, err := stack.Push(context.Background(), scopeSpec{
				Scope:        v1.Hook_SCOPE_TASK_BACKUP,
				TaskName:     "backup",
				RepoID:       repo.Id,
				FallbackRepo: repo,
				PlanID:       plan.Id,
			})
			require.NoError(t, err)
			require.NoError(t, frame.Pop(context.Background(), tc.res))
			mu.Lock()
			got := append([]string(nil), paths...)
			mu.Unlock()
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestScopeStackExitContextReattachesRootCancel(t *testing.T) {
	t.Parallel()

	t.Run("cancelled popCtx with live rootCtx runs exit hooks without deadline", func(t *testing.T) {
		t.Parallel()
		var pairedErr error
		var pairedHasDeadline bool
		var statelessErr error
		var statelessHasDeadline bool

		reg := types.DefaultRegistry().Clone()
		types.RegisterDual(reg, &recordingDualHandler{
			name: "cmd",
			onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "x", nil
			},
			onExit: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				pairedErr = ctx.Err()
				_, pairedHasDeadline = ctx.Deadline()
				return nil
			},
			onExec: func(ctx context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Edge == v1.Hook_EDGE_EXIT {
					statelessErr = ctx.Err()
					_, statelessHasDeadline = ctx.Deadline()
				}
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "paired"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "stateless"}},
			},
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		rootCtx, rootCancel := context.WithCancel(context.Background())
		defer rootCancel()
		stack := newScopeStack(orch, rootCtx)
		frame, err := stack.Push(context.Background(), scopeSpec{
			Scope:        v1.Hook_SCOPE_TASK_BACKUP,
			TaskName:     "backup",
			RepoID:       repo.Id,
			FallbackRepo: repo,
			PlanID:       plan.Id,
		})
		require.NoError(t, err)

		popCtx, popCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		popCancel()
		require.NoError(t, frame.Pop(popCtx, tasks.ScopeResult{Status: tasks.ScopeStatusCancelled, Err: context.Canceled}))
		assert.NoError(t, pairedErr)
		assert.False(t, pairedHasDeadline)
		assert.NoError(t, statelessErr)
		assert.False(t, statelessHasDeadline)
	})

	t.Run("rootCtx cancelled mid-exit cancels paired hook with cause and skips stateless hooks", func(t *testing.T) {
		t.Parallel()
		causeErr := errors.New("daemon shutdown")
		enteredExit := make(chan struct{})
		var observedCause error
		var statelessRan bool

		reg := types.DefaultRegistry().Clone()
		types.RegisterDual(reg, &recordingDualHandler{
			name: "cmd",
			onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "x", nil
			},
			onExit: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				close(enteredExit)
				<-ctx.Done()
				observedCause = context.Cause(ctx)
				return ctx.Err()
			},
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Edge == v1.Hook_EDGE_EXIT {
					statelessRan = true
				}
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "paired"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "stateless"}},
			},
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		rootCtx, rootCancel := context.WithCancelCause(context.Background())
		stack := newScopeStack(orch, rootCtx)
		frame, err := stack.Push(context.Background(), scopeSpec{
			Scope:        v1.Hook_SCOPE_TASK_BACKUP,
			TaskName:     "backup",
			RepoID:       repo.Id,
			FallbackRepo: repo,
			PlanID:       plan.Id,
		})
		require.NoError(t, err)

		popDone := make(chan error, 1)
		go func() {
			popDone <- frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess})
		}()

		select {
		case <-enteredExit:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for paired Exit to start")
		}
		rootCancel(causeErr)

		select {
		case <-popDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Pop to finish after rootCtx cancellation")
		}
		assert.ErrorIs(t, observedCause, causeErr)
		assert.False(t, statelessRan)
	})

	t.Run("rootCtx already cancelled before Pop still calls paired Exit with canceled ctx and skips stateless hooks", func(t *testing.T) {
		t.Parallel()
		var pairedCalled bool
		var pairedCtxErr error
		var statelessRan bool

		reg := types.DefaultRegistry().Clone()
		types.RegisterDual(reg, &recordingDualHandler{
			name: "cmd",
			onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "x", nil
			},
			onExit: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				pairedCalled = true
				pairedCtxErr = ctx.Err()
				return nil
			},
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Edge == v1.Hook_EDGE_EXIT {
					statelessRan = true
				}
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "paired"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "stateless"}},
			},
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		rootCtx, rootCancel := context.WithCancel(context.Background())
		stack := newScopeStack(orch, rootCtx)
		frame, err := stack.Push(context.Background(), scopeSpec{
			Scope:        v1.Hook_SCOPE_TASK_BACKUP,
			TaskName:     "backup",
			RepoID:       repo.Id,
			FallbackRepo: repo,
			PlanID:       plan.Id,
		})
		require.NoError(t, err)

		rootCancel()
		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		assert.True(t, pairedCalled)
		assert.ErrorIs(t, pairedCtxErr, context.Canceled)
		assert.False(t, statelessRan)
	})
}

func TestScopeFramePopIgnoresOnErrorCancel(t *testing.T) {
	t.Parallel()

	findHookOps := func(t *testing.T, opLog *oplog.OpLog, edge v1.Hook_Edge) []*v1.Operation {
		t.Helper()
		var ops []*v1.Operation
		require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if rh := op.GetOperationRunHook(); rh != nil && rh.Edge == edge {
				ops = append(ops, op)
			}
			return nil
		}))
		return ops
	}

	t.Run("bracketed exit hook ON_ERROR_CANCEL is ignored on Pop", func(t *testing.T) {
		t.Parallel()
		var edges []v1.Hook_Edge
		reg := types.DefaultRegistry().Clone()
		types.RegisterDual(reg, &recordingDualHandler{
			name: "cmd",
			onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "entered", nil
			},
			onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				return errors.New("exit boom")
			},
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				edges = append(edges, ev.Edge)
				return nil
			},
		})

		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				OnError:  v1.Hook_ON_ERROR_CANCEL,
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "paired"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SUCCESS}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "on-ok"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "on-err"}},
			},
		}

		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		frame, err := stack.Push(context.Background(), scopeSpec{
			Scope:        v1.Hook_SCOPE_TASK_BACKUP,
			TaskName:     "backup",
			RepoID:       repo.Id,
			FallbackRepo: repo,
			PlanID:       plan.Id,
		})
		require.NoError(t, err)

		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SUCCESS}, edges)

		exitOps := findHookOps(t, opLog, v1.Hook_EDGE_EXIT)
		require.Len(t, exitOps, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, exitOps[0].Status)
	})

	t.Run("stateless exit hook ON_ERROR_CANCEL is ignored on Pop", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.RegisterHandler(&recordingStatelessHandler{
			name: "cmd",
			fn: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) error {
				return errors.New("stateless exit boom")
			},
		})

		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}}},
				OnError:  v1.Hook_ON_ERROR_CANCEL,
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "on-exit"}},
			},
		}

		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		frame, err := stack.Push(context.Background(), scopeSpec{
			Scope:        v1.Hook_SCOPE_TASK_BACKUP,
			TaskName:     "backup",
			RepoID:       repo.Id,
			FallbackRepo: repo,
			PlanID:       plan.Id,
		})
		require.NoError(t, err)

		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))

		exitOps := findHookOps(t, opLog, v1.Hook_EDGE_EXIT)
		require.Len(t, exitOps, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, exitOps[0].Status)
	})
}
