package orchestrator

import (
	"context"
	"errors"
	"io"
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
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingHandler struct {
	name       string
	actionType reflect.Type
	liveOp     bool
	onEnter    func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) (func(context.Context, types.EdgeEvent) error, error)
	onExec     func(ctx context.Context, ev types.EdgeEvent, h *v1.Hook) error
}

func (h *recordingHandler) Name() string {
	if h.name != "" {
		return h.name
	}
	return "cmd"
}

func (h *recordingHandler) ActionType() reflect.Type {
	if h.actionType != nil {
		return h.actionType
	}
	return reflect.TypeOf(&v1.Hook_ActionCommand{})
}

func (h *recordingHandler) Descriptor() *v1.HookTypeDescriptor { return nil }

func (h *recordingHandler) Bind(hk *v1.Hook, triggers []*v1.Hook_ScopeTrigger) types.BoundHook {
	isBracket := false
	for _, trig := range triggers {
		if trig != nil && len(trig.Edges) == 0 {
			isBracket = true
			break
		}
	}
	return types.BoundHook{
		Name:    h.Name(),
		Binding: &recordingBinding{h: h, hook: hk, paired: isBracket || h.onExec == nil},
	}
}

type recordingBinding struct {
	h      *recordingHandler
	hook   *v1.Hook
	paired bool
	exitFn func(context.Context, types.EdgeEvent) error
	op     types.Op
}

func (b *recordingBinding) OnEdge(ctx context.Context, ev types.EdgeEvent, ops types.OpRunner) error {
	if b.paired {
		if !ev.IsEnter() || b.h.onEnter == nil {
			return nil
		}
		if b.h.liveOp {
			op, err := ops.StartOp(ctx, ev)
			if err != nil {
				return err
			}
			exitFn, enterErr := b.h.onEnter(op.Ctx(), ev, b.hook)
			if enterErr != nil {
				return op.Finish(enterErr)
			}
			if exitFn == nil {
				return op.Finish(nil)
			}
			b.exitFn = exitFn
			b.op = op
			return nil
		}
		var exitFn func(context.Context, types.EdgeEvent) error
		err := types.RunOp(ctx, ops, ev, func(opCtx context.Context) error {
			var enterErr error
			exitFn, enterErr = b.h.onEnter(opCtx, ev, b.hook)
			return enterErr
		})
		if err != nil {
			return err
		}
		b.exitFn = exitFn
		return nil
	}
	if b.h.onExec != nil {
		return types.RunOp(ctx, ops, ev, func(opCtx context.Context) error {
			return b.h.onExec(opCtx, ev, b.hook)
		})
	}
	return nil
}

func (b *recordingBinding) Teardown(ctx context.Context, ev types.EdgeEvent, ops types.OpRunner) error {
	if b.op != nil {
		op, exitFn := b.op, b.exitFn
		b.op = nil
		b.exitFn = nil
		return op.Finish(exitFn(ctx, ev))
	}
	if b.exitFn == nil {
		return nil
	}
	exitFn := b.exitFn
	b.exitFn = nil
	return types.RunOp(ctx, ops, ev, func(opCtx context.Context) error {
		return exitFn(opCtx, ev)
	})
}

func cmdHook(scope v1.Hook_Scope, cmd string, onErr v1.Hook_OnError, edges ...v1.Hook_Edge) *v1.Hook {
	return &v1.Hook{
		Triggers: []*v1.Hook_ScopeTrigger{{Scope: scope, Edges: edges}},
		OnError:  onErr,
		Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: cmd}},
	}
}

func bgScopeHook(scope v1.Hook_Scope, onErr v1.Hook_OnError) *v1.Hook {
	return &v1.Hook{
		Triggers: []*v1.Hook_ScopeTrigger{{Scope: scope}},
		OnError:  onErr,
		Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "serve"}},
	}
}

func newScopeTestOrch(t *testing.T, repo *v1.Repo, plan *v1.Plan, reg *types.HandlerRegistry) (*Orchestrator, *oplog.OpLog) {
	t.Helper()
	var plans []*v1.Plan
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

func pushTestFrame(orch *Orchestrator, rootCtx, pushCtx context.Context, scope v1.Hook_Scope, repo *v1.Repo, plan *v1.Plan) (*ScopeStack, *ScopeFrame, error) {
	stack := newScopeStack(orch, rootCtx)
	frame, err := stack.Push(pushCtx, scopeSpec{
		Scope:        scope,
		TaskName:     "test",
		RepoID:       repo.Id,
		FallbackRepo: repo,
		PlanID:       plan.Id,
	})
	return stack, frame, err
}

func queryHookOps(t *testing.T, opLog *oplog.OpLog, edge v1.Hook_Edge) []*v1.Operation {
	t.Helper()
	var ops []*v1.Operation
	require.NoError(t, opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if rh := op.GetOperationRunHook(); rh != nil && (edge == v1.Hook_EDGE_UNSPECIFIED || rh.Edge == edge) {
			ops = append(ops, op)
		}
		return nil
	}))
	return ops
}

func TestScopeStackPartialEnterLIFOUnwind(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		secondOnError  v1.Hook_OnError
		failFirstExit  bool
		wantExitEdges  []v1.Hook_Edge
		wantFatal      bool
		wantCancel     bool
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
		{
			name:          "ON_ERROR_CANCEL with fatal Phase 2a teardown failure fires EDGE_EXIT_ERROR",
			secondOnError: v1.Hook_ON_ERROR_CANCEL,
			failFirstExit: true,
			wantExitEdges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR},
			wantCancel:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var seq []string
			var statelessExitEdges []v1.Hook_Edge

			reg := types.DefaultRegistry().Clone()
			reg.Register(&recordingHandler{
				onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
					id := hk.GetActionCommand().GetCommand()
					mu.Lock()
					seq = append(seq, "enter:"+id)
					mu.Unlock()
					if id == "fail" {
						return nil, errors.New("enter failed")
					}
					return func(context.Context, types.EdgeEvent) error {
						mu.Lock()
						seq = append(seq, "exit:"+id)
						mu.Unlock()
						if tc.failFirstExit && id == "h1" {
							return errors.New("unwind boom")
						}
						return nil
					}, nil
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
			firstOnErr := v1.Hook_ON_ERROR_IGNORE
			if tc.failFirstExit {
				firstOnErr = v1.Hook_ON_ERROR_FATAL
			}
			plan.Hooks = []*v1.Hook{
				cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "h1", firstOnErr),
				cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "h2", v1.Hook_ON_ERROR_IGNORE),
				cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "fail", tc.secondOnError),
				cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "on-err", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
				cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "on-exit", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT),
			}

			orch, _ := newScopeTestOrch(t, repo, plan, reg)
			stack, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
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
	reg.Register(&recordingHandler{
		onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
			id := hk.GetActionCommand().GetCommand()
			return func(ctx context.Context, _ types.EdgeEvent) error {
				exitOrder = append(exitOrder, id)
				exitCtxErrs = append(exitCtxErrs, ctx.Err())
				if id == "second" {
					return errors.New("teardown boom")
				}
				return nil
			}, nil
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
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "first", v1.Hook_ON_ERROR_IGNORE),
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "second", v1.Hook_ON_ERROR_RETRY_1MINUTE),
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "alert", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
	}

	orch, _ := newScopeTestOrch(t, repo, plan, reg)
	_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
	require.NoError(t, err)

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	popErr := frame.Pop(cancelledCtx, tasks.ScopeResult{Status: tasks.ScopeStatusSuccess})
	require.ErrorContains(t, popErr, "teardown boom")
	var retryErr *tasks.TaskRetryError
	assert.False(t, errors.As(popErr, &retryErr), "exit hook retry policy must be stripped")
	assert.Equal(t, []string{"second", "first"}, exitOrder)
	assert.Equal(t, []error{nil, nil}, exitCtxErrs)
	assert.Contains(t, seenErrMsg, "teardown boom")

	assert.NoError(t, frame.Pop(cancelledCtx, tasks.ScopeResult{Status: tasks.ScopeStatusError}))
	assert.Equal(t, []string{"second", "first"}, exitOrder)
}

func TestScopeStackDeadlineVsCancelAndTeardownEscalation(t *testing.T) {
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
			reg.Register(&recordingHandler{
				onExec: func(ctx context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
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
				cmdHook(v1.Hook_SCOPE_TASK_CHECK, "err", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
				cmdHook(v1.Hook_SCOPE_TASK_CHECK, "exit", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT),
			}
			orch, _ := newScopeTestOrch(t, repo, plan, reg)
			_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_CHECK, repo, plan)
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

	t.Run("pre-expired deadline on Push still fires EDGE_EXIT_ERROR", func(t *testing.T) {
		t.Parallel()
		var gotEdges []v1.Hook_Edge
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				gotEdges = append(gotEdges, ev.Edge)
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_CHECK, "h", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT_ERROR),
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()

		_, _, err := pushTestFrame(orch, context.Background(), ctx, v1.Hook_SCOPE_TASK_CHECK, repo, plan)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}, gotEdges)
	})

	t.Run("Phase 2a teardown error replaces stale context.Canceled", func(t *testing.T) {
		t.Parallel()
		var seenErr string
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				return func(context.Context, types.EdgeEvent) error { return errors.New("unmount busy") }, nil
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
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "mount", v1.Hook_ON_ERROR_FATAL),
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "alert", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorContains(t, frame.Pop(ctx, tasks.ScopeResult{Status: tasks.ScopeStatusCancelled, Err: context.Canceled}), "unmount busy")
		assert.Contains(t, seenErr, "unmount busy")
	})

	t.Run("exit hook ON_ERROR_RETRY under DeadlineExceeded fails instead of being ignored", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(context.Context, types.EdgeEvent, *v1.Hook) error {
				return context.DeadlineExceeded
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "retry-exit", v1.Hook_ON_ERROR_RETRY_1MINUTE, v1.Hook_EDGE_EXIT),
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)

		popErr := frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess})
		require.ErrorIs(t, popErr, context.DeadlineExceeded)
		var retryErr *tasks.TaskRetryError
		assert.False(t, errors.As(popErr, &retryErr), "exit hook retry policy must be stripped")
	})
}

func TestScopeStackLiveLogBackgroundCommand(t *testing.T) {
	t.Parallel()
	bgType := reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{})

	t.Run("keeps single OperationRunHook INPROGRESS until Pop succeeds", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			name:       "background_command",
			actionType: bgType,
			liveOp:     true,
			onEnter: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				assert.NotNil(t, ctx)
				return func(context.Context, types.EdgeEvent) error { return nil }, nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{bgScopeHook(v1.Hook_SCOPE_FLOW, v1.Hook_ON_ERROR_IGNORE)}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_FLOW, repo, plan)
		require.NoError(t, err)

		ops := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
		require.Len(t, ops, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_INPROGRESS, ops[0].Status)

		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		opsAfter := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
		require.Len(t, opsAfter, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, opsAfter[0].Status)
	})

	t.Run("marks single OperationRunHook ERROR on Enter failure or Exit crash", func(t *testing.T) {
		t.Parallel()
		for _, failOnEnter := range []bool{true, false} {
			reg := types.DefaultRegistry().Clone()
			reg.Register(&recordingHandler{
				name:       "background_command",
				actionType: bgType,
				liveOp:     true,
				onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
					if failOnEnter {
						return nil, errors.New("ready failed")
					}
					return func(context.Context, types.EdgeEvent) error { return errors.New("crashed mid-scope") }, nil
				},
			})
			repo := makeTestRepo(t, "repo1")
			plan := makeTestPlan("plan1", repo.Id)
			plan.Hooks = []*v1.Hook{bgScopeHook(v1.Hook_SCOPE_FLOW, v1.Hook_ON_ERROR_FATAL)}
			orch, opLog := newScopeTestOrch(t, repo, plan, reg)
			_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_FLOW, repo, plan)
			if failOnEnter {
				require.ErrorContains(t, err, "ready failed")
				assert.Nil(t, frame)
			} else {
				require.NoError(t, err)
				require.ErrorContains(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}), "crashed mid-scope")
			}
			ops := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
			require.Len(t, ops, 1)
			assert.Equal(t, v1.OperationStatus_STATUS_ERROR, ops[0].Status)
		}
	})

	t.Run("mid-scope CancelOperation marks live OperationRunHook USER_CANCELLED", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			name:       "background_command",
			actionType: bgType,
			liveOp:     true,
			onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				return func(context.Context, types.EdgeEvent) error { return nil }, nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{bgScopeHook(v1.Hook_SCOPE_FLOW, v1.Hook_ON_ERROR_IGNORE)}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		ls, err := logstore.NewLogStore(t.TempDir())
		require.NoError(t, err)
		t.Cleanup(func() { _ = ls.Close() })
		orch.logStore = ls
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_FLOW, repo, plan)
		require.NoError(t, err)

		ops := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
		require.Len(t, ops, 1)
		require.NoError(t, orch.CancelOperation(ops[0].Id, v1.OperationStatus_STATUS_USER_CANCELLED))
		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))

		opsAfter := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
		require.Len(t, opsAfter, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, opsAfter[0].Status)
		rc, err := ls.Open(opsAfter[0].Logref)
		require.NoError(t, err)
		defer rc.Close()
		logBytes, err := io.ReadAll(rc)
		require.NoError(t, err)
		assert.NotContains(t, string(logBytes), "task finished")
		assert.Contains(t, string(logBytes), "task failed")
	})

	t.Run("parent flow cancel leaves cleanly-stopped live hook SUCCESS and failed teardown ERROR", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			teardownErr error
			wantStatus  v1.OperationStatus
		}{
			{name: "clean teardown", teardownErr: nil, wantStatus: v1.OperationStatus_STATUS_SUCCESS},
			{name: "failed teardown", teardownErr: errors.New("sigkill timeout"), wantStatus: v1.OperationStatus_STATUS_ERROR},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reg := types.DefaultRegistry().Clone()
				reg.Register(&recordingHandler{
					name:       "background_command",
					actionType: bgType,
					liveOp:     true,
					onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
						return func(context.Context, types.EdgeEvent) error { return tc.teardownErr }, nil
					},
				})
				repo := makeTestRepo(t, "repo1")
				plan := makeTestPlan("plan1", repo.Id)
				plan.Hooks = []*v1.Hook{bgScopeHook(v1.Hook_SCOPE_FLOW, v1.Hook_ON_ERROR_RETRY_1MINUTE)}
				orch, opLog := newScopeTestOrch(t, repo, plan, reg)

				flowTok := orch.cancels.NewToken()
				flowCtx, detach := flowTok.WithContext(context.Background())
				defer detach()
				_, frame, err := pushTestFrame(orch, context.Background(), flowCtx, v1.Hook_SCOPE_FLOW, repo, plan)
				require.NoError(t, err)

				// Cancel the parent flow (NOT the hook op directly).
				flowTok.Cancel(v1.OperationStatus_STATUS_USER_CANCELLED)
				popErr := frame.Pop(flowCtx, tasks.ScopeResult{Status: tasks.ScopeStatusCancelled})
				if tc.teardownErr != nil {
					require.ErrorContains(t, popErr, "sigkill timeout")
				} else {
					require.NoError(t, popErr)
				}

				opsAfter := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
				require.Len(t, opsAfter, 1)
				assert.Equal(t, tc.wantStatus, opsAfter[0].Status)
			})
		}
	})

	t.Run("panic in enter hook unwinds previously entered hook and pops frame", func(t *testing.T) {
		t.Parallel()
		var unwound bool
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			name:       "background_command",
			actionType: bgType,
			liveOp:     false,
			onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				if hk.GetActionBackgroundCommand().GetCommand() == "second" {
					panic("enter boom")
				}
				return func(context.Context, types.EdgeEvent) error {
					unwound = true
					return nil
				}, nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				OnError:  v1.Hook_ON_ERROR_IGNORE,
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "first"}},
			},
			{
				OnError:  v1.Hook_ON_ERROR_IGNORE,
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "second"}},
			},
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		stack := newScopeStack(orch, context.Background())
		require.Panics(t, func() {
			_, _ = stack.Push(context.Background(), scopeSpec{
				Scope:        v1.Hook_SCOPE_FLOW,
				TaskName:     "backup",
				RepoID:       repo.Id,
				FallbackRepo: repo,
				PlanID:       plan.Id,
			})
		})
		assert.True(t, unwound, "first hook must be torn down when second hook panics")
		assert.Nil(t, stack.Top(), "frame must be popped after panic")
		ops := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
		require.Len(t, ops, 3)
		assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, ops[0].Status)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, ops[1].Status)
		assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, ops[2].Status)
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
			_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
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

	setup := func(t *testing.T, rootCtx context.Context, onExit func(ctx context.Context) error, onStateless func(ctx context.Context) error) *ScopeFrame {
		t.Helper()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				return func(ctx context.Context, _ types.EdgeEvent) error { return onExit(ctx) }, nil
			},
			onExec: func(ctx context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				if ev.Edge == v1.Hook_EDGE_EXIT && onStateless != nil {
					return onStateless(ctx)
				}
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "paired", v1.Hook_ON_ERROR_IGNORE),
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "stateless", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT),
		}
		orch, _ := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, rootCtx, context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)
		return frame
	}

	t.Run("cancelled popCtx with live rootCtx runs exit hooks without deadline", func(t *testing.T) {
		t.Parallel()
		var pairedErr, statelessErr error
		var pairedHasDeadline, statelessHasDeadline bool
		rootCtx, rootCancel := context.WithCancel(context.Background())
		defer rootCancel()
		frame := setup(t, rootCtx,
			func(ctx context.Context) error { pairedErr = ctx.Err(); _, pairedHasDeadline = ctx.Deadline(); return nil },
			func(ctx context.Context) error { statelessErr = ctx.Err(); _, statelessHasDeadline = ctx.Deadline(); return nil },
		)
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
		rootCtx, rootCancel := context.WithCancelCause(context.Background())
		frame := setup(t, rootCtx,
			func(ctx context.Context) error {
				close(enteredExit)
				<-ctx.Done()
				observedCause = context.Cause(ctx)
				return ctx.Err()
			},
			func(context.Context) error { statelessRan = true; return nil },
		)
		popDone := make(chan error, 1)
		go func() { popDone <- frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}) }()

		select {
		case <-enteredExit:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for paired Exit to start")
		}
		rootCancel(causeErr)

		select {
		case <-popDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Pop after rootCtx cancel")
		}
		assert.ErrorIs(t, observedCause, causeErr)
		assert.False(t, statelessRan)
	})

	t.Run("rootCtx already cancelled before Pop still calls paired Exit with canceled ctx and skips stateless hooks", func(t *testing.T) {
		t.Parallel()
		var pairedCalled, statelessRan bool
		var pairedCtxErr error
		rootCtx, rootCancel := context.WithCancel(context.Background())
		frame := setup(t, rootCtx,
			func(ctx context.Context) error { pairedCalled = true; pairedCtxErr = ctx.Err(); return nil },
			func(context.Context) error { statelessRan = true; return nil },
		)
		rootCancel()
		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		assert.True(t, pairedCalled)
		assert.ErrorIs(t, pairedCtxErr, context.Canceled)
		assert.False(t, statelessRan)
	})
}

func TestScopeFramePopIgnoresOnErrorCancel(t *testing.T) {
	t.Parallel()

	t.Run("bracketed exit hook ON_ERROR_CANCEL is ignored on Pop", func(t *testing.T) {
		t.Parallel()
		var edges []v1.Hook_Edge
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				return func(context.Context, types.EdgeEvent) error { return errors.New("exit boom") }, nil
			},
			onExec: func(_ context.Context, ev types.EdgeEvent, _ *v1.Hook) error {
				edges = append(edges, ev.Edge)
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "paired", v1.Hook_ON_ERROR_CANCEL),
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "on-ok", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_SUCCESS),
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "on-err", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)
		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		assert.Equal(t, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SUCCESS}, edges)

		exitOps := queryHookOps(t, opLog, v1.Hook_EDGE_EXIT)
		require.Len(t, exitOps, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, exitOps[0].Status)
	})

	t.Run("stateless exit hook ON_ERROR_CANCEL is ignored on Pop", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onExec: func(context.Context, types.EdgeEvent, *v1.Hook) error {
				return errors.New("stateless exit boom")
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "on-exit", v1.Hook_ON_ERROR_CANCEL, v1.Hook_EDGE_EXIT),
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)
		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))

		exitOps := queryHookOps(t, opLog, v1.Hook_EDGE_EXIT)
		require.Len(t, exitOps, 1)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, exitOps[0].Status)
	})
}

func TestScopeStackLazyOpCreation(t *testing.T) {
	t.Parallel()

	t.Run("exit-only hooks and failed ON_ERROR_IGNORE teardown create no extra ops", func(t *testing.T) {
		t.Parallel()
		reg := types.DefaultRegistry().Clone()
		reg.Register(&recordingHandler{
			onEnter: func(context.Context, types.EdgeEvent, *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
				return nil, errors.New("enter failed")
			},
			onExec: func(context.Context, types.EdgeEvent, *v1.Hook) error {
				return nil
			},
		})
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "bracket-fail", v1.Hook_ON_ERROR_IGNORE),
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "exit-only", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT),
			cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "err-only", v1.Hook_ON_ERROR_IGNORE, v1.Hook_EDGE_EXIT_ERROR),
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, reg)
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)
		assert.Len(t, queryHookOps(t, opLog, v1.Hook_EDGE_ENTER), 1)

		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		assert.Len(t, queryHookOps(t, opLog, v1.Hook_EDGE_EXIT), 1)
		assert.Empty(t, queryHookOps(t, opLog, v1.Hook_EDGE_EXIT_ERROR))
	})

	t.Run("exit_command-only command bracket creates 0 Enter ops and 1 Exit op", func(t *testing.T) {
		t.Parallel()
		repo := makeTestRepo(t, "repo1")
		plan := makeTestPlan("plan1", repo.Id)
		plan.Hooks = []*v1.Hook{
			{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				OnError:  v1.Hook_ON_ERROR_IGNORE,
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{ExitCommand: "echo bye"}},
			},
		}
		orch, opLog := newScopeTestOrch(t, repo, plan, types.DefaultRegistry().Clone())
		_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
		require.NoError(t, err)
		assert.Empty(t, queryHookOps(t, opLog, v1.Hook_EDGE_ENTER))

		require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
		assert.Len(t, queryHookOps(t, opLog, v1.Hook_EDGE_EXIT), 1)
	})
}

func TestScopeStackPartialEnterRetryWithFatalTeardownStripsRetry(t *testing.T) {
	t.Parallel()
	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		onEnter: func(_ context.Context, _ types.EdgeEvent, hk *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
			if hk.GetActionCommand().GetCommand() == "fail-retry" {
				return nil, errors.New("retryable enter failed")
			}
			return func(context.Context, types.EdgeEvent) error {
				return errors.New("fatal teardown boom")
			}, nil
		},
	})
	repo := makeTestRepo(t, "repo1")
	plan := makeTestPlan("plan1", repo.Id)
	plan.Hooks = []*v1.Hook{
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "ok-then-fatal-exit", v1.Hook_ON_ERROR_FATAL),
		cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "fail-retry", v1.Hook_ON_ERROR_RETRY_1MINUTE),
	}
	orch, _ := newScopeTestOrch(t, repo, plan, reg)
	_, _, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_TASK_BACKUP, repo, plan)
	require.ErrorContains(t, err, "fatal teardown boom")
	var retryErr *tasks.TaskRetryError
	assert.False(t, errors.As(err, &retryErr), "fatal teardown failure during unwind must strip TaskRetryError")
}

func TestScopeStackOpenHookOpFailureAppliesErrorPolicy(t *testing.T) {
	t.Parallel()
	orch := &Orchestrator{}
	repo := makeTestRepo(t, "repo1")
	plan := makeTestPlan("plan1", repo.Id)
	hk := cmdHook(v1.Hook_SCOPE_TASK_BACKUP, "fatal-hook", v1.Hook_ON_ERROR_FATAL, v1.Hook_EDGE_ENTER)
	frame := &ScopeFrame{
		stack:  newScopeStack(orch, context.Background()),
		scope:  v1.Hook_SCOPE_TASK_BACKUP,
		repo:   repo,
		plan:   plan,
		planID: plan.Id,
	}
	b := hookBinding{title: "fatal-hook", hook: hk}
	ev := types.EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_ENTER}
	r := frame.opRunnerFor(b)

	runErr := types.RunOp(context.Background(), r, ev, func(context.Context) error {
		t.Fatal("fn must not be invoked when startHookSession fails")
		return nil
	})
	var fatalErr *hook.HookErrorFatal
	assert.ErrorAs(t, runErr, &fatalErr)

	_, startErr := r.StartOp(context.Background(), ev)
	assert.ErrorAs(t, startErr, &fatalErr)
}

func TestScopeStackHookOpCancelPropagatesToBinding(t *testing.T) {
	t.Parallel()
	var bindingCtx context.Context
	reg := types.DefaultRegistry().Clone()
	reg.Register(&recordingHandler{
		name:       "background_command",
		actionType: reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}),
		liveOp:     true,
		onEnter: func(ctx context.Context, _ types.EdgeEvent, _ *v1.Hook) (func(context.Context, types.EdgeEvent) error, error) {
			bindingCtx = ctx
			return func(context.Context, types.EdgeEvent) error { return nil }, nil
		},
	})
	repo := makeTestRepo(t, "repo1")
	plan := makeTestPlan("plan1", repo.Id)
	plan.Hooks = []*v1.Hook{bgScopeHook(v1.Hook_SCOPE_FLOW, v1.Hook_ON_ERROR_IGNORE)}
	orch, opLog := newScopeTestOrch(t, repo, plan, reg)
	_, frame, err := pushTestFrame(orch, context.Background(), context.Background(), v1.Hook_SCOPE_FLOW, repo, plan)
	require.NoError(t, err)
	require.NotNil(t, bindingCtx)
	require.NoError(t, bindingCtx.Err())

	ops := queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED)
	require.Len(t, ops, 1)
	require.NoError(t, orch.CancelOperation(ops[0].Id, v1.OperationStatus_STATUS_USER_CANCELLED))
	assert.Eventually(t, func() bool {
		return errors.Is(bindingCtx.Err(), context.Canceled)
	}, 2*time.Second, 5*time.Millisecond)
	require.NoError(t, frame.Pop(context.Background(), tasks.ScopeResult{Status: tasks.ScopeStatusSuccess}))
}

func TestNewHookOperationDefaultsAndLabels(t *testing.T) {
	t.Parallel()
	frame := &ScopeFrame{
		repo:       &v1.Repo{Id: "repo1", Guid: "guid1"},
		flowID:     7,
		parentOpID: 42,
	}
	op := frame.newHookOperation(hookBinding{
		title:      "command hook repo/repo1/hook/0",
		actionName: "actionCommand",
		ownerID:    "repo1",
		hookIndex:  0,
	}, types.EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER})
	assert.Equal(t, tasks.PlanForSystemTasks, op.GetPlanId())
	assert.Equal(t, "repo1", op.GetRepoId())
	assert.Equal(t, "guid1", op.GetRepoGuid())
	assert.Equal(t, int64(7), op.GetFlowId())
	assert.Empty(t, op.GetDisplayMessage())
	rh := op.GetOperationRunHook()
	assert.Equal(t, v1.Hook_SCOPE_FLOW, rh.GetScope())
	assert.Equal(t, v1.Hook_EDGE_ENTER, rh.GetEdge())
	assert.Equal(t, int64(42), rh.GetParentOp())
	assert.Equal(t, "command hook repo/repo1/hook/0", rh.GetName())
	assert.Equal(t, "actionCommand", rh.GetActionName())
	assert.Equal(t, "repo1", rh.GetOwnerId())
	assert.Equal(t, int32(0), rh.GetHookIndex())

	legacyFrame := &ScopeFrame{
		repo:       &v1.Repo{Id: "repo1"},
		planID:     "plan1",
		flowID:     9,
		parentOpID: 11,
	}
	legacyOp := legacyFrame.newHookOperation(hookBinding{
		title:      "docker_lifecycle hook plan/plan1/hook/2",
		actionName: "actionDockerLifecycle",
		ownerID:    "plan1",
		hookIndex:  2,
	}, types.EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_ENTER})
	assert.Equal(t, "plan1", legacyOp.GetPlanId())
	assert.Empty(t, legacyOp.GetDisplayMessage())
	assert.Equal(t, v1.Hook_CONDITION_SNAPSHOT_START, legacyOp.GetOperationRunHook().GetCondition())
	assert.Equal(t, "actionDockerLifecycle", legacyOp.GetOperationRunHook().GetActionName())
	assert.Equal(t, "plan1", legacyOp.GetOperationRunHook().GetOwnerId())
	assert.Equal(t, int32(2), legacyOp.GetOperationRunHook().GetHookIndex())
}

func TestStartHookSessionPreCancelledSkipsOpLogAdd(t *testing.T) {
	t.Parallel()
	repo := makeTestRepo(t, "repo1")
	plan := makeTestPlan("plan1", repo.Id)
	orch, opLog := newScopeTestOrch(t, repo, plan, types.DefaultRegistry().Clone())

	var reg cancelRegistry
	tok := reg.NewToken()
	tok.Cancel(v1.OperationStatus_STATUS_USER_CANCELLED)
	preCtx, detach := tok.WithContext(context.Background())
	defer detach()

	stack := newScopeStack(orch, context.Background())
	frame := &ScopeFrame{
		stack:  stack,
		scope:  v1.Hook_SCOPE_FLOW,
		planID: plan.Id,
		repo:   repo,
	}
	b := hookBinding{
		title: "pre-cancelled",
		hook:  &v1.Hook{OnError: v1.Hook_ON_ERROR_FATAL},
	}
	ev := types.EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER}

	op, err := frame.opRunnerFor(b).StartOp(preCtx, ev)
	assert.Nil(t, op)
	require.Error(t, err)
	assert.True(t, errors.Is(err, tasks.TaskCancelledError{}))
	assert.True(t, errors.Is(err, context.Canceled))
	assert.Empty(t, queryHookOps(t, opLog, v1.Hook_EDGE_UNSPECIFIED))
}
