package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/hook"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

type scopeSpec struct {
	Scope        v1.Hook_Scope
	TaskName     string
	RepoID       string
	FallbackRepo *v1.Repo
	PlanID       string
	FlowID       int64
	ParentOpID   int64
	StartedAt    time.Time
}

type hookBinding struct {
	title      string
	hook       *v1.Hook
	bound      types.BoundHook
	isPlanHook bool
}

type exitEntry struct {
	title     string
	hook      *v1.Hook
	scope     v1.Hook_Scope
	exitFn    types.ExitFunc
	live      *opSession
	liveStart time.Time
	liveTask  tasks.Task
}

// ScopeStack tracks nested SCOPE_FLOW / SCOPE_TASK* frames for one execution.
type ScopeStack struct {
	orch    *Orchestrator
	rootCtx context.Context
	frames  []*ScopeFrame
}

func newScopeStack(orch *Orchestrator, rootCtx context.Context) *ScopeStack {
	if rootCtx == nil {
		rootCtx = context.Background()
	}
	return &ScopeStack{
		orch:    orch,
		rootCtx: rootCtx,
	}
}

// exitContext detaches cancellation and deadlines from baseCtx (so a
// cancelled flow/task can still run its exit hooks to completion) while
// reattaching cancellation to the stack's rootCtx (so orchestrator/daemon
// shutdown still cancels exit hooks).
func (s *ScopeStack) exitContext(baseCtx context.Context) (context.Context, context.CancelFunc) {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	detached := context.WithoutCancel(baseCtx)
	if s == nil || s.rootCtx == nil {
		return detached, func() {}
	}
	ctx, cancel := context.WithCancelCause(detached)
	if s.rootCtx.Err() != nil {
		cancel(context.Cause(s.rootCtx))
		return ctx, func() {}
	}
	stop := context.AfterFunc(s.rootCtx, func() {
		cancel(context.Cause(s.rootCtx))
	})
	return ctx, func() {
		stop()
		cancel(nil)
	}
}

func (s *ScopeStack) curTime() time.Time {
	if s != nil && s.orch != nil {
		return s.orch.curTime()
	}
	return time.Now()
}

func (s *ScopeStack) Top() *ScopeFrame {
	if s == nil || len(s.frames) == 0 {
		return nil
	}
	return s.frames[len(s.frames)-1]
}

// AssertInScope verifies that scope is active on the current top frame
// (directly or via its specialization chain, e.g. SCOPE_TASK_BACKUP satisfies SCOPE_TASK).
func (s *ScopeStack) AssertInScope(scope v1.Hook_Scope) error {
	top := s.Top()
	if top == nil {
		return fmt.Errorf("scope %v is not active (empty scope stack)", scope)
	}
	if !slices.Contains(spec.ScopeChain(top.scope), scope) {
		return fmt.Errorf("scope %v is not active (current scope is %v)", scope, top.scope)
	}
	return nil
}

// ScopeFrame represents one active scope (flow or task) with snapshotted hooks,
// entered paired-hook exit closures, and outcome roll-up state.
type ScopeFrame struct {
	stack       *ScopeStack
	scope       v1.Hook_Scope
	taskName    string
	planID      string
	repo        *v1.Repo
	plan        *v1.Plan
	flowID      int64
	parentOpID  int64
	startedAt   time.Time
	hooks       []hookBinding // repo hooks (outer) followed by plan hooks (inner)
	exitStack   []exitEntry
	taskResult  tasks.ScopeResult
	childResult tasks.ScopeResult
	popped      bool
}

func chainExtraVars(prev, next func(*tasks.HookVars)) func(*tasks.HookVars) {
	if prev == nil {
		return next
	}
	if next == nil {
		return prev
	}
	return func(hv *tasks.HookVars) {
		prev(hv)
		next(hv)
	}
}

func (f *ScopeFrame) reportOutcome(res tasks.ScopeResult) {
	if f == nil {
		return
	}
	prevExtra := f.taskResult.ExtraVars
	f.taskResult.Merge(res)
	f.taskResult.ExtraVars = chainExtraVars(prevExtra, res.ExtraVars)
}

func (s *ScopeStack) registry() *types.HandlerRegistry {
	if s.orch != nil && s.orch.hookRegistry != nil {
		return s.orch.hookRegistry
	}
	return types.DefaultRegistry()
}

func (s *ScopeStack) snapshotBindings(cfg *v1.Config, sp scopeSpec) ([]hookBinding, *v1.Repo, *v1.Plan) {
	if cfg == nil {
		return nil, sp.FallbackRepo, &v1.Plan{Id: sp.PlanID}
	}
	realPlan := config.FindPlan(cfg, sp.PlanID)
	plan := realPlan
	if plan == nil {
		plan = &v1.Plan{Id: sp.PlanID}
	}
	repo := config.FindRepo(cfg, sp.RepoID)
	if repo == nil {
		// Pending/unsaved repo: keep a hookless frame without failing.
		return nil, sp.FallbackRepo, plan
	}

	reg := s.registry()
	var bindings []hookBinding
	appendFrom := func(hooks []*v1.Hook, prefix string, isPlan bool) {
		for idx, h := range hooks {
			if h == nil || h.Action == nil {
				continue
			}
			triggers := spec.EffectiveTriggers(h)
			if len(triggers) == 0 {
				continue
			}
			bound, err := reg.Bind(h, triggers)
			if err != nil {
				zap.L().Warn("skipping hook with no registered handler",
					zap.String("target", fmt.Sprintf("%s/%d", prefix, idx)),
					zap.String("action", spec.ActionJSONName(h)))
				continue
			}
			bindings = append(bindings, hookBinding{
				title:      fmt.Sprintf("%s hook %s/%d", bound.Name, prefix, idx),
				hook:       h,
				bound:      bound,
				isPlanHook: isPlan,
			})
		}
	}

	appendFrom(repo.GetHooks(), fmt.Sprintf("repo/%s/hook", repo.Id), false)
	if realPlan != nil {
		appendFrom(realPlan.GetHooks(), fmt.Sprintf("plan/%s/hook", realPlan.Id), true)
	}
	return bindings, repo, plan
}

func (s *ScopeStack) Push(ctx context.Context, sp scopeSpec) (*ScopeFrame, error) {
	if sp.Scope == v1.Hook_SCOPE_UNSPECIFIED {
		return nil, errors.New("cannot push SCOPE_UNSPECIFIED")
	}
	if sp.Scope == v1.Hook_SCOPE_FLOW {
		if len(s.frames) != 0 {
			return nil, fmt.Errorf("SCOPE_FLOW must be pushed on an empty stack (depth=%d)", len(s.frames))
		}
	} else if spec.IsTaskScope(sp.Scope) {
		if len(s.frames) > 1 || (len(s.frames) == 1 && s.frames[0].scope != v1.Hook_SCOPE_FLOW) {
			return nil, fmt.Errorf("task scope %v cannot be nested at depth=%d", sp.Scope, len(s.frames))
		}
	} else {
		return nil, fmt.Errorf("unsupported scope %v", sp.Scope)
	}

	var cfg *v1.Config
	if s.orch != nil {
		cfg, _ = s.orch.effectiveConfig()
	}
	bindings, repo, plan := s.snapshotBindings(cfg, sp)

	startedAt := sp.StartedAt
	if startedAt.IsZero() {
		startedAt = s.curTime()
	}

	frame := &ScopeFrame{
		stack:      s,
		scope:      sp.Scope,
		taskName:   sp.TaskName,
		planID:     sp.PlanID,
		repo:       repo,
		plan:       plan,
		flowID:     sp.FlowID,
		parentOpID: sp.ParentOpID,
		startedAt:  startedAt,
		hooks:      bindings,
	}
	s.frames = append(s.frames, frame)

	chain := spec.ScopeChain(sp.Scope)
	for _, b := range frame.hooks {
		var (
			matchedScope v1.Hook_Scope
			matchedEdge  v1.Hook_Edge
		)
		if b.bound.Paired {
			matchedScope = firstMatchingScope(b.bound.Triggers, chain)
			if matchedScope == v1.Hook_SCOPE_UNSPECIFIED {
				continue
			}
			matchedEdge = v1.Hook_EDGE_ENTER
		} else {
			matchedScope, matchedEdge = firstMatchingTrigger(b.bound.Triggers, chain, []v1.Hook_Edge{v1.Hook_EDGE_ENTER})
			if matchedEdge == v1.Hook_EDGE_UNSPECIFIED {
				continue
			}
		}

		if err := ctx.Err(); err != nil {
			_ = frame.exit(ctx, tasks.ScopeResult{Err: err}, false)
			return nil, err
		}

		var err error
		if b.bound.Paired {
			var entry exitEntry
			var hasExit bool
			entry, hasExit, err = frame.runPairedEnter(ctx, b, matchedScope)
			if err == nil && hasExit {
				frame.exitStack = append(frame.exitStack, entry)
			}
		} else {
			err = frame.runHookOp(ctx, b.title, b.hook, matchedScope, matchedEdge, tasks.ScopeResult{}, func(hCtx context.Context, ev types.EdgeEvent) error {
				return b.bound.Execute(hCtx, ev, b.hook)
			})
		}
		if err != nil {
			if handledErr := translateHookError(false, ctx, b.title, err); handledErr != nil {
				_ = frame.exit(ctx, tasks.ScopeResult{Err: handledErr}, false)
				return nil, handledErr
			}
		}
	}

	return frame, nil
}

// translateHookError maps a policy-wrapped hook error into an orchestrator control
// error for either the Enter or Exit phase in one place.
func translateHookError(isExit bool, parentCtx context.Context, title string, err error) error {
	if err == nil {
		return nil
	}
	if !isExit && parentCtx != nil && parentCtx.Err() != nil {
		return fmt.Errorf("%v: %w", title, err)
	}
	if !hook.IsHaltingError(err) {
		return nil
	}
	var cancelErr *hook.HookErrorRequestCancel
	if errors.As(err, &cancelErr) {
		if isExit {
			zap.L().Warn("ignoring ON_ERROR_CANCEL on exit hook; operation already completed",
				zap.String("hook", title),
				zap.Error(cancelErr.Err),
			)
			return nil
		}
		return fmt.Errorf("%v: %w: %w", title, tasks.TaskCancelledError{}, cancelErr.Err)
	}
	var retryErr *hook.HookErrorRetry
	if errors.As(err, &retryErr) {
		if isExit {
			zap.L().Warn("ignoring retry policy on post-completion hook; operation already committed",
				zap.String("hook_phase", title),
				zap.Error(err),
			)
			if retryErr.Err != nil {
				return fmt.Errorf("%s (retry disallowed after completion): %w", title, retryErr.Err)
			}
			return fmt.Errorf("%s (retry disallowed after completion): %v", title, err)
		}
		return fmt.Errorf("%v: %w", title, &tasks.TaskRetryError{
			Err:     retryErr.Err,
			Backoff: retryErr.Backoff,
		})
	}
	return fmt.Errorf("%v: %w", title, err)
}

func exitCandidateEdges(status tasks.ScopeStatus, scopeEntered bool) []v1.Hook_Edge {
	if !scopeEntered {
		if status == tasks.ScopeStatusError {
			return []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}
		}
		return nil
	}
	switch status {
	case tasks.ScopeStatusWarning:
		return []v1.Hook_Edge{v1.Hook_EDGE_EXIT_WARNING, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusSkipped:
		return []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SKIPPED, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusError:
		return []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusCancelled, tasks.ScopeStatusRetrying:
		return []v1.Hook_Edge{v1.Hook_EDGE_EXIT}
	default:
		return []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SUCCESS, v1.Hook_EDGE_EXIT}
	}
}

func (f *ScopeFrame) popFromStack() {
	f.popped = true
	s := f.stack
	if s == nil {
		return
	}
	if n := len(s.frames); n > 0 && s.frames[n-1] == f {
		s.frames = s.frames[:n-1]
		return
	}
	for i := len(s.frames) - 1; i >= 0; i-- {
		if s.frames[i] == f {
			s.frames = append(s.frames[:i], s.frames[i+1:]...)
			return
		}
	}
}

func (f *ScopeFrame) mergeResults(res tasks.ScopeResult) tasks.ScopeResult {
	merged := f.childResult
	merged.Merge(f.taskResult)
	merged.Merge(res)
	merged.ExtraVars = chainExtraVars(f.taskResult.ExtraVars, res.ExtraVars)
	merged.Status = merged.Status.Resolve()
	return merged
}

func (f *ScopeFrame) rollUpToParent(merged tasks.ScopeResult) {
	if parent := f.stack.Top(); parent != nil {
		// Propagate only generic outcome state; never leak task-local ExtraVars.
		parent.childResult.Merge(tasks.ScopeResult{
			Status:  merged.Status,
			Err:     merged.Err,
			Warning: merged.Warning,
		})
	}
}

// Pop unwinds all entered paired hooks in LIFO order (Phase 2a), runs matching
// stateless exit hooks (Phase 2b), and rolls outcome status up to the parent frame.
// Pop is idempotent and safe to both defer and call explicitly.
func (f *ScopeFrame) Pop(ctx context.Context, res tasks.ScopeResult) error {
	return f.exit(ctx, res, true)
}

func (f *ScopeFrame) exit(ctx context.Context, res tasks.ScopeResult, scopeEntered bool) error {
	if f == nil || f.popped {
		return nil
	}
	f.popFromStack()

	merged := f.mergeResults(res)
	if merged.Err != nil && merged.Status < tasks.ScopeStatusRetrying {
		merged.Status = tasks.ClassifyScopeError(ctx, merged.Err)
	}

	var exitErr error
	if unwindErr := f.runExitStack(ctx, &merged); unwindErr != nil {
		exitErr = multierr.Append(exitErr, unwindErr)
		merged.Merge(tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: unwindErr})
	}

	if candidateEdges := exitCandidateEdges(merged.Status, scopeEntered); len(candidateEdges) > 0 {
		if statErr := f.runStatelessExitHooks(ctx, &merged, candidateEdges); statErr != nil {
			exitErr = multierr.Append(exitErr, statErr)
		}
	}

	f.rollUpToParent(merged)
	return exitErr
}

func (f *ScopeFrame) openHookOp(ctx context.Context, title string, h *v1.Hook, scope v1.Hook_Scope, edge v1.Hook_Edge, keepOpen bool) (tasks.Task, *opSession, error) {
	legacyCond := spec.TriggerToCondition(scope, edge)
	hookTask := hook.NewRunHookTask(title, f.repo, f.planID, f.flowID, f.parentOpID, h, scope, edge, legacyCond, nil)

	o := f.stack.orch
	if o == nil {
		st := tasks.ScheduledTask{Task: hookTask, Op: &v1.Operation{}}
		sess, err := startOpSession(nil, ctx, &st, opSessionOpts{normalizeCancelErr: false})
		return hookTask, sess, err
	}

	st, err := o.createScheduledTask(hookTask, o.curTime())
	if err != nil {
		return hookTask, nil, fmt.Errorf("creating task for hook: %w", err)
	}
	sessionParent := ctx
	if keepOpen {
		// Live op context outlives Enter until Exit completes or the user cancels the hook op.
		sessionParent = context.Background()
	}
	sess, err := startOpSession(o, sessionParent, &st, opSessionOpts{normalizeCancelErr: false})
	if err != nil {
		return hookTask, nil, err
	}
	return hookTask, sess, nil
}

func (f *ScopeFrame) runPairedEnter(ctx context.Context, b hookBinding, matchedScope v1.Hook_Scope) (exitEntry, bool, error) {
	if !b.bound.LiveOp {
		var exitFn types.ExitFunc
		err := f.runHookOp(ctx, b.title, b.hook, matchedScope, v1.Hook_EDGE_ENTER, tasks.ScopeResult{}, func(hCtx context.Context, ev types.EdgeEvent) error {
			var enterErr error
			exitFn, enterErr = b.bound.Enter(hCtx, ev, b.hook)
			return enterErr
		})
		if err != nil || exitFn == nil {
			return exitEntry{}, false, err
		}
		return exitEntry{title: b.title, hook: b.hook, scope: matchedScope, exitFn: exitFn}, true, nil
	}

	start := time.Now()
	hookTask, sess, err := f.openHookOp(ctx, b.title, b.hook, matchedScope, v1.Hook_EDGE_ENTER, true)
	if err != nil {
		return exitEntry{}, false, err
	}

	enterCtx, enterCancel := context.WithCancel(ctx)
	stopWatch := context.AfterFunc(sess.Ctx(), enterCancel)

	logCtx := sess.WithLog(enterCtx)
	logger := sess.Logger(logCtx)
	ev := f.buildEdgeEvent(matchedScope, v1.Hook_EDGE_ENTER, tasks.ScopeResult{}, logger)
	ev.LiveCtx = sess.Ctx()

	exitFn, enterErr := b.bound.Enter(logCtx, ev, b.hook)
	stopWatch()

	if enterErr != nil {
		policyErr := hook.ApplyErrorPolicyForContext(enterCtx, b.hook.GetOnError(), enterErr)
		logAndRecordTaskResult(enterCtx, logger, hookTask, start, policyErr)
		_ = sess.FinishWithCtx(enterCtx, policyErr)
		enterCancel()
		return exitEntry{}, false, policyErr
	}
	enterCancel()
	if exitFn == nil {
		logAndRecordTaskResult(sess.Ctx(), logger, hookTask, start, nil)
		_ = sess.Finish(nil)
		return exitEntry{}, false, nil
	}
	return exitEntry{
		title:     b.title,
		hook:      b.hook,
		scope:     matchedScope,
		exitFn:    exitFn,
		live:      sess,
		liveStart: start,
		liveTask:  hookTask,
	}, true, nil
}

func (f *ScopeFrame) runExitStack(ctx context.Context, merged *tasks.ScopeResult) error {
	unwindCtx, cancel := f.stack.exitContext(ctx)
	defer cancel()
	var multiErr error
	for i := len(f.exitStack) - 1; i >= 0; i-- {
		entry := f.exitStack[i]
		var err error
		if entry.live != nil {
			logCtx := entry.live.WithLog(unwindCtx)
			logger := entry.live.Logger(logCtx)
			ev := f.buildEdgeEvent(entry.scope, v1.Hook_EDGE_EXIT, *merged, logger)
			err = hook.ApplyErrorPolicyForContext(logCtx, entry.hook.GetOnError(), entry.exitFn(logCtx, ev))
			logAndRecordTaskResult(logCtx, logger, entry.liveTask, entry.liveStart, err)
			err = entry.live.FinishWithCtx(logCtx, err)
		} else {
			err = f.runHookOp(unwindCtx, entry.title, entry.hook, entry.scope, v1.Hook_EDGE_EXIT, *merged, func(hCtx context.Context, ev types.EdgeEvent) error {
				return entry.exitFn(hCtx, ev)
			})
		}
		if exitErr := translateHookError(true, unwindCtx, entry.title, err); exitErr != nil {
			multiErr = multierr.Append(multiErr, exitErr)
		}
	}
	f.exitStack = nil
	return multiErr
}

func (f *ScopeFrame) runStatelessExitHooks(ctx context.Context, merged *tasks.ScopeResult, candidateEdges []v1.Hook_Edge) error {
	runCtx, cancel := f.stack.exitContext(ctx)
	defer cancel()

	chain := spec.ScopeChain(f.scope)
	var multiErr error
	dispatch := func(isPlan bool) {
		for _, b := range f.hooks {
			if runCtx.Err() != nil {
				return
			}
			if b.isPlanHook != isPlan || b.bound.Paired {
				continue
			}
			matchedScope, matchedEdge := firstMatchingTrigger(b.bound.Triggers, chain, candidateEdges)
			if matchedEdge == v1.Hook_EDGE_UNSPECIFIED {
				continue
			}
			err := f.runHookOp(runCtx, b.title, b.hook, matchedScope, matchedEdge, *merged, func(hCtx context.Context, ev types.EdgeEvent) error {
				return b.bound.Execute(hCtx, ev, b.hook)
			})
			if exitErr := translateHookError(true, runCtx, b.title, err); exitErr != nil {
				multiErr = multierr.Append(multiErr, exitErr)
			}
		}
	}
	// Plan hooks (inner) exit before Repo hooks (outer).
	dispatch(true)
	dispatch(false)
	return multiErr
}

func (f *ScopeFrame) buildEdgeEvent(scope v1.Hook_Scope, edge v1.Hook_Edge, res tasks.ScopeResult, logger *zap.Logger) types.EdgeEvent {
	now := f.stack.curTime()
	hv := tasks.HookVars{
		Task:    f.taskName,
		Event:   spec.TriggerToCondition(scope, edge),
		Scope:   scope,
		Edge:    edge,
		Repo:    f.repo,
		Plan:    f.plan,
		CurTime: now,
	}
	if !f.startedAt.IsZero() {
		hv.Duration = now.Sub(f.startedAt)
	}
	if res.ExtraVars != nil {
		res.ExtraVars(&hv)
	}
	if res.Err != nil {
		hv.Error = res.Err.Error()
	} else if res.Warning != "" {
		hv.Error = res.Warning
	}
	return types.EdgeEvent{
		Scope:  scope,
		Edge:   edge,
		Vars:   hv,
		Logger: logger,
	}
}

func (f *ScopeFrame) runHookOp(ctx context.Context, title string, h *v1.Hook, scope v1.Hook_Scope, edge v1.Hook_Edge, res tasks.ScopeResult, fn func(context.Context, types.EdgeEvent) error) error {
	start := time.Now()
	hookTask, sess, err := f.openHookOp(ctx, title, h, scope, edge, false)
	if err != nil {
		return err
	}
	defer sess.Close()

	hCtx := sess.Ctx()
	logger := sess.Logger(hCtx)
	ev := f.buildEdgeEvent(scope, edge, res, logger)
	runErr := hook.ApplyErrorPolicyForContext(hCtx, h.GetOnError(), fn(hCtx, ev))
	logAndRecordTaskResult(hCtx, logger, hookTask, start, runErr)
	return sess.Finish(runErr)
}

func firstMatchingScope(triggers []*v1.Hook_ScopeTrigger, chain []v1.Hook_Scope) v1.Hook_Scope {
	for _, sc := range chain {
		for _, trig := range triggers {
			if trig != nil && trig.Scope == sc && len(trig.Edges) == 0 {
				return sc
			}
		}
	}
	return v1.Hook_SCOPE_UNSPECIFIED
}

func firstMatchingTrigger(triggers []*v1.Hook_ScopeTrigger, chain []v1.Hook_Scope, candidateEdges []v1.Hook_Edge) (v1.Hook_Scope, v1.Hook_Edge) {
	for _, edge := range candidateEdges {
		for _, sc := range chain {
			for _, trig := range triggers {
				if trig != nil && trig.Scope == sc && slices.Contains(trig.Edges, edge) {
					return sc, edge
				}
			}
		}
	}
	return v1.Hook_SCOPE_UNSPECIFIED, v1.Hook_EDGE_UNSPECIFIED
}
