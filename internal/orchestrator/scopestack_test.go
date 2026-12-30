package orchestrator

import (
	"context"
	"errors"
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

type recordingScopedHandler struct {
	name    string
	onEnter func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) (string, error)
	onExit  func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook, state string) error
}

func (h *recordingScopedHandler) Name() string                       { return h.name }
func (h *recordingScopedHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionScopedCommand{}) }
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
			types.RegisterStateful(reg, &recordingScopedHandler{
				name: "scoped",
				onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (string, error) {
					id := hk.GetActionScopedCommand().GetEnterCommand()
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
			})
			reg.RegisterHandler(&recordingStatelessHandler{
				name: "cmd",
				fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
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
					Triggers:            []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
					Action:              &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "h1"}},
				},
				{
					Triggers:            []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
					Action:              &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "h2"}},
				},
				{
					Triggers:            []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
					OnError:             tc.secondOnError,
					Action:              &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "fail"}},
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
			stack := newScopeStack(orch)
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
	types.RegisterStateful(reg, &recordingScopedHandler{
		name: "scoped",
		onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (string, error) {
			return hk.GetActionScopedCommand().GetEnterCommand(), nil
		},
		onExit: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook, id string) error {
			exitOrder = append(exitOrder, id)
			exitCtxErrs = append(exitCtxErrs, ctx.Err())
			if id == "second" {
				return errors.New("teardown boom")
			}
			return nil
		},
	})
	reg.RegisterHandler(&recordingStatelessHandler{
		name: "notify",
		fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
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
			Action:   &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "first"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
			OnError:  v1.Hook_ON_ERROR_RETRY_1MINUTE,
			Action:   &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "second"}},
		},
		{
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
			Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "alert"}},
		},
	}

	orch, _ := newScopeTestOrch(t, repo, plan, reg)
	stack := newScopeStack(orch)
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
			stack := newScopeStack(orch)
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
		stack := newScopeStack(orch)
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
		types.RegisterStateful(reg, &recordingScopedHandler{
			name: "scoped",
			onEnter: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook) (string, error) {
				return "x", nil
			},
			onExit: func(_ context.Context, _ types.EdgeEvent, _ *v1.Hook, _ string) error {
				return errors.New("unmount busy")
			},
		})
		reg.RegisterHandler(&recordingStatelessHandler{
			name: "cmd",
			fn: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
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
				Action:   &v1.Hook_ActionScopedCommand{ActionScopedCommand: &v1.Hook_ScopedCommand{EnterCommand: "mount"}},
			},
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "alert"}},
			},
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch)
		frame, err := stack.Push(context.Background(), scopeSpec{Scope: v1.Hook_SCOPE_TASK_BACKUP, TaskName: "backup", RepoID: repo.Id, FallbackRepo: repo, PlanID: plan.Id})
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorContains(t, frame.Pop(ctx, tasks.ScopeResult{Status: tasks.ScopeStatusCancelled, Err: context.Canceled}), "unmount busy")
		assert.Contains(t, seenErr, "unmount busy")
	})
}
