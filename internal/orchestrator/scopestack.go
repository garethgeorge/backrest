package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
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

const defaultScopedExitTimeout = 2 * time.Minute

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
	triggers   []*v1.Hook_ScopeTrigger
	stateless  types.Handler
	scoped     types.ScopedHandler
	isPlanHook bool
}

type exitEntry struct {
	title              string
	hook               *v1.Hook
	scope              v1.Hook_Scope
	exitFn             types.ExitFunc
	timeout            time.Duration
	liveOp             *v1.Operation
	liveLogWriter      io.WriteCloser
	liveRegisteredOpID int64
	liveCtx            context.Context
	liveCancel         context.CancelFunc
	liveLogger         *zap.Logger
}

// ScopeStack tracks nested SCOPE_FLOW / SCOPE_TASK* frames for one execution
// and owns ephemeral legacy Docker flow state for its lifetime.
type ScopeStack struct {
	orch         *Orchestrator
	frames       []*ScopeFrame
	legacyDocker *types.LegacyDockerFlowState
}

func newScopeStack(orch *Orchestrator) *ScopeStack {
	return &ScopeStack{
		orch:         orch,
		legacyDocker: &types.LegacyDockerFlowState{},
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
	repoID      string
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
			sh, shErr := reg.GetScopedHandler(h)
			hh, hhErr := reg.GetHandler(h)
			if shErr == nil && (hasBracketTriggers(triggers) || hhErr != nil) {
				bindings = append(bindings, hookBinding{
					title:      fmt.Sprintf("%s hook %s/%d", sh.Name(), prefix, idx),
					hook:       h,
					triggers:   triggers,
					scoped:     sh,
					isPlanHook: isPlan,
				})
				continue
			}
			if hhErr == nil {
				bindings = append(bindings, hookBinding{
					title:      fmt.Sprintf("%s hook %s/%d", hh.Name(), prefix, idx),
					hook:       h,
					triggers:   triggers,
					stateless:  hh,
					isPlanHook: isPlan,
				})
				continue
			}
			zap.L().Warn("skipping hook with no registered handler",
				zap.String("target", fmt.Sprintf("%s/%d", prefix, idx)),
				zap.String("action", spec.ActionJSONName(h)))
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
		repoID:     sp.RepoID,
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
			exitFn       types.ExitFunc
			err          error
		)
		if b.scoped != nil {
			matchedScope = firstMatchingScope(b.triggers, chain)
			if matchedScope == v1.Hook_SCOPE_UNSPECIFIED {
				continue
			}
			matchedEdge = v1.Hook_EDGE_ENTER
			if err := ctx.Err(); err != nil {
				status := tasks.ClassifyScopeError(ctx, err)
				frame.unwindAndPopOnEnterFailure(ctx, tasks.ScopeResult{Status: status, Err: err}, status == tasks.ScopeStatusError)
				return nil, err
			}
			if live, ok := b.scoped.(types.LiveLogScopedHandler); ok && live.KeepOpOpenUntilExit() {
				var entry exitEntry
				var hasExit bool
				entry, hasExit, err = frame.runLiveScopedEnter(ctx, b, matchedScope)
				if err == nil {
					if hasExit {
						frame.exitStack = append(frame.exitStack, entry)
					}
					continue
				}
			} else {
				err = frame.runHookOp(ctx, b.title, b.hook, matchedScope, matchedEdge, func(hCtx context.Context, ev types.EdgeEvent) error {
					var enterErr error
					exitFn, enterErr = b.scoped.Enter(hCtx, ev, b.hook)
					return enterErr
				})
				if err == nil {
					if exitFn != nil {
						frame.exitStack = append(frame.exitStack, exitEntry{
							title:   b.title,
							hook:    b.hook,
							scope:   matchedScope,
							exitFn:  exitFn,
							timeout: scopedExitTimeout(b.hook, frame.plan),
						})
					}
					continue
				}
			}
		} else {
			matchedScope, matchedEdge = firstMatchingTrigger(b, chain, []v1.Hook_Edge{v1.Hook_EDGE_ENTER})
			if matchedEdge == v1.Hook_EDGE_UNSPECIFIED {
				continue
			}
			if err := ctx.Err(); err != nil {
				status := tasks.ClassifyScopeError(ctx, err)
				frame.unwindAndPopOnEnterFailure(ctx, tasks.ScopeResult{Status: status, Err: err}, status == tasks.ScopeStatusError)
				return nil, err
			}
			err = frame.runHookOp(ctx, b.title, b.hook, matchedScope, matchedEdge, func(hCtx context.Context, ev types.EdgeEvent) error {
				return b.stateless.Execute(hCtx, ev, b.hook)
			})
			if err == nil {
				continue
			}
		}

		if handledErr, abort, isFatal := classifyEnterHookError(ctx, b.title, err); abort {
			status := tasks.ClassifyScopeError(ctx, handledErr)
			frame.unwindAndPopOnEnterFailure(ctx, tasks.ScopeResult{Status: status, Err: handledErr}, isFatal)
			return nil, handledErr
		}
	}

	return frame, nil
}

func wrapHookControlError(title string, err error, allowRetry bool) error {
	var cancelErr *hook.HookErrorRequestCancel
	if errors.As(err, &cancelErr) {
		return fmt.Errorf("%v: %w: %w", title, tasks.TaskCancelledError{}, cancelErr.Err)
	}
	var retryErr *hook.HookErrorRetry
	if errors.As(err, &retryErr) {
		wrapped := &tasks.TaskRetryError{
			Err:     retryErr.Err,
			Backoff: retryErr.Backoff,
		}
		if allowRetry {
			return fmt.Errorf("%v: %w", title, wrapped)
		}
		return tasks.PostCompletionHookError(zap.L(), title, wrapped)
	}
	return fmt.Errorf("%v: %w", title, err)
}

func classifyEnterHookError(parentCtx context.Context, title string, err error) (outErr error, abort bool, isFatal bool) {
	if parentCtx != nil && parentCtx.Err() != nil {
		return fmt.Errorf("%v: %w", title, err), true, !errors.Is(parentCtx.Err(), context.Canceled)
	}
	if !hook.IsHaltingError(err) {
		return nil, false, false
	}
	var fatalErr *hook.HookErrorFatal
	isFatal = errors.As(err, &fatalErr)
	return wrapHookControlError(title, err, true), true, isFatal
}

func (f *ScopeFrame) unwindAndPopOnEnterFailure(ctx context.Context, res tasks.ScopeResult, fireExitErrorOnly bool) {
	f.popFromStack()
	merged := f.mergeResults(res)
	if unwindErr := f.runExitStack(ctx, &merged); unwindErr != nil {
		merged.Merge(tasks.ScopeResult{Status: tasks.ScopeStatusError, Err: unwindErr})
	}
	if fireExitErrorOnly {
		_ = f.runStatelessExitHooks(ctx, &merged, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR})
	}
	f.rollUpToParent(merged)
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

	var candidateEdges []v1.Hook_Edge
	switch merged.Status {
	case tasks.ScopeStatusSuccess:
		candidateEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SUCCESS, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusWarning:
		candidateEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT_WARNING, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusSkipped:
		candidateEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SKIPPED, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusError:
		candidateEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR, v1.Hook_EDGE_EXIT}
	case tasks.ScopeStatusCancelled, tasks.ScopeStatusRetrying:
		candidateEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT}
	default:
		candidateEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT_SUCCESS, v1.Hook_EDGE_EXIT}
	}

	if statErr := f.runStatelessExitHooks(ctx, &merged, candidateEdges); statErr != nil {
		exitErr = multierr.Append(exitErr, statErr)
	}

	f.rollUpToParent(merged)
	return exitErr
}

func closeLiveOp(
	o *Orchestrator,
	op *v1.Operation,
	logWriter io.WriteCloser,
	registeredOpID int64,
	liveCancel context.CancelFunc,
	finalizeCtx context.Context,
	err error,
) {
	cancelStatus := o.getCancelStatus(registeredOpID)
	if op != nil {
		o.finalizeOp(finalizeCtx, op, err, cancelStatus)
	}
	o.finishOpRegistration(registeredOpID, logWriter)
	if liveCancel != nil {
		liveCancel()
	}
}

func (f *ScopeFrame) runLiveScopedEnter(ctx context.Context, b hookBinding, matchedScope v1.Hook_Scope) (exitEntry, bool, error) {
	o := f.stack.orch
	if o == nil {
		ev := f.buildEdgeEvent(ctx, matchedScope, v1.Hook_EDGE_ENTER, tasks.ScopeResult{}, zap.NewNop())
		exitFn, err := b.scoped.Enter(ctx, ev, b.hook)
		if err != nil {
			return exitEntry{}, false, hook.ApplyErrorPolicyForContext(ctx, b.hook.GetOnError(), err)
		}
		if exitFn == nil {
			return exitEntry{}, false, nil
		}
		return exitEntry{
			title:   b.title,
			hook:    b.hook,
			scope:   matchedScope,
			exitFn:  exitFn,
			timeout: scopedExitTimeout(b.hook, f.plan),
		}, true, nil
	}

	legacyCond := spec.TriggerToCondition(matchedScope, v1.Hook_EDGE_ENTER)
	hookTask := hook.NewRunHookTask(b.title, f.repo, f.planID, f.flowID, f.parentOpID, b.hook, matchedScope, v1.Hook_EDGE_ENTER, legacyCond, nil)
	st, err := o.createScheduledTask(hookTask, o.curTime())
	if err != nil {
		return exitEntry{}, false, fmt.Errorf("creating task for hook: %w", err)
	}

	// Live op context outlives Enter until Exit completes or the user cancels the hook op.
	liveCtx, liveCancel := context.WithCancel(context.Background())
	op, logWriter, registeredOpID, earlyCancelled, earlyErr := o.beginOpExecution(liveCtx, liveCancel, &st, 0, nil)
	if earlyCancelled {
		liveCancel()
		return exitEntry{}, false, earlyErr
	}

	enterCtx, enterCancel := context.WithCancel(ctx)
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-stopWatch:
		case <-liveCtx.Done():
			enterCancel()
		}
	}()

	logCtx := contextWithOpLogWriter(enterCtx, logWriter)
	logger := newTaskRunnerImpl(o, hookTask, op).Logger(logCtx)
	ev := f.buildEdgeEvent(logCtx, matchedScope, v1.Hook_EDGE_ENTER, tasks.ScopeResult{}, logger)
	ev.LiveCtx = liveCtx

	exitFn, enterErr := b.scoped.Enter(logCtx, ev, b.hook)
	close(stopWatch)

	if enterErr != nil {
		policyErr := hook.ApplyErrorPolicyForContext(enterCtx, b.hook.GetOnError(), enterErr)
		closeLiveOp(o, op, logWriter, registeredOpID, liveCancel, enterCtx, policyErr)
		enterCancel()
		return exitEntry{}, false, policyErr
	}
	enterCancel()
	if exitFn == nil {
		closeLiveOp(o, op, logWriter, registeredOpID, liveCancel, liveCtx, nil)
		return exitEntry{}, false, nil
	}

	return exitEntry{
		title:              b.title,
		hook:               b.hook,
		scope:              matchedScope,
		exitFn:             exitFn,
		timeout:            scopedExitTimeout(b.hook, f.plan),
		liveOp:             op,
		liveLogWriter:      logWriter,
		liveRegisteredOpID: registeredOpID,
		liveCtx:            liveCtx,
		liveCancel:         liveCancel,
		liveLogger:         logger,
	}, true, nil
}

func (f *ScopeFrame) runExitStack(ctx context.Context, merged *tasks.ScopeResult) error {
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	var multiErr error
	for i := len(f.exitStack) - 1; i >= 0; i-- {
		entry := f.exitStack[i]
		unwindCtx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), entry.timeout)
		var err error
		if entry.liveOp != nil && f.stack.orch != nil {
			logCtx := contextWithOpLogWriter(unwindCtx, entry.liveLogWriter)
			logger := entry.liveLogger
			if logger == nil {
				logger = zap.L()
			}
			ev := f.buildEdgeEvent(logCtx, entry.scope, v1.Hook_EDGE_EXIT, *merged, logger)
			err = hook.ApplyErrorPolicyForContext(logCtx, entry.hook.GetOnError(), entry.exitFn(logCtx, ev))
			finalizeCtx := logCtx
			opErr := err
			if entry.liveCtx != nil && entry.liveCtx.Err() != nil {
				finalizeCtx = entry.liveCtx
				if opErr == nil {
					opErr = entry.liveCtx.Err()
				}
			}
			closeLiveOp(f.stack.orch, entry.liveOp, entry.liveLogWriter, entry.liveRegisteredOpID, entry.liveCancel, finalizeCtx, opErr)
		} else {
			err = f.runHookOpWithResult(unwindCtx, entry.title, entry.hook, entry.scope, v1.Hook_EDGE_EXIT, *merged, func(hCtx context.Context, ev types.EdgeEvent) error {
				return entry.exitFn(hCtx, ev)
			})
		}
		cancel()
		if err != nil && hook.IsHaltingError(err) {
			multiErr = multierr.Append(multiErr, wrapHookControlError(entry.title, err, false))
		}
	}
	f.exitStack = nil
	return multiErr
}

func (f *ScopeFrame) runStatelessExitHooks(ctx context.Context, merged *tasks.ScopeResult, candidateEdges []v1.Hook_Edge) error {
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	runCtx := baseCtx
	var cancel context.CancelFunc
	if baseCtx.Err() != nil {
		runCtx, cancel = context.WithTimeout(context.WithoutCancel(baseCtx), 30*time.Second)
		defer cancel()
	}

	chain := spec.ScopeChain(f.scope)
	var multiErr error
	dispatch := func(isPlan bool) {
		for _, b := range f.hooks {
			if b.isPlanHook != isPlan || b.stateless == nil {
				continue
			}
			matchedScope, matchedEdge := firstMatchingTrigger(b, chain, candidateEdges)
			if matchedEdge == v1.Hook_EDGE_UNSPECIFIED {
				continue
			}
			err := f.runHookOpWithResult(runCtx, b.title, b.hook, matchedScope, matchedEdge, *merged, func(hCtx context.Context, ev types.EdgeEvent) error {
				return b.stateless.Execute(hCtx, ev, b.hook)
			})
			if err != nil && hook.IsHaltingError(err) {
				multiErr = multierr.Append(multiErr, wrapHookControlError(b.title, err, false))
			}
		}
	}
	// Plan hooks (inner) exit before Repo hooks (outer).
	dispatch(true)
	dispatch(false)
	return multiErr
}

func (f *ScopeFrame) buildEdgeEvent(ctx context.Context, scope v1.Hook_Scope, edge v1.Hook_Edge, res tasks.ScopeResult, logger *zap.Logger) types.EdgeEvent {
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
		Scope:             scope,
		Edge:              edge,
		Vars:              hv,
		Logger:            logger,
		LegacyDockerState: f.stack.legacyDocker,
	}
}

func (f *ScopeFrame) runHookOp(ctx context.Context, title string, h *v1.Hook, scope v1.Hook_Scope, edge v1.Hook_Edge, fn func(context.Context, types.EdgeEvent) error) error {
	return f.runHookOpWithResult(ctx, title, h, scope, edge, tasks.ScopeResult{}, fn)
}

func (f *ScopeFrame) runHookOpWithResult(ctx context.Context, title string, h *v1.Hook, scope v1.Hook_Scope, edge v1.Hook_Edge, res tasks.ScopeResult, fn func(context.Context, types.EdgeEvent) error) error {
	legacyCond := spec.TriggerToCondition(scope, edge)
	hookTask := hook.NewRunHookTask(
		title,
		f.repo,
		f.planID,
		f.flowID,
		f.parentOpID,
		h,
		scope,
		edge,
		legacyCond,
		func(hCtx context.Context, runner tasks.TaskRunner) error {
			ev := f.buildEdgeEvent(hCtx, scope, edge, res, runner.Logger(hCtx))
			return fn(hCtx, ev)
		},
	)
	if f.stack.orch == nil {
		return hookTask.Run(ctx, tasks.ScheduledTask{Task: hookTask, Op: &v1.Operation{}}, newTaskRunnerImpl(nil, hookTask, nil))
	}
	st, err := f.stack.orch.createScheduledTask(hookTask, f.stack.orch.curTime())
	if err != nil {
		return fmt.Errorf("creating task for hook: %w", err)
	}
	return f.stack.orch.runSingleOp(ctx, &st, 0, nil, nil)
}

func hasBracketTriggers(triggers []*v1.Hook_ScopeTrigger) bool {
	for _, trig := range triggers {
		if trig != nil && len(trig.Edges) == 0 {
			return true
		}
	}
	return false
}

func firstMatchingScope(triggers []*v1.Hook_ScopeTrigger, chain []v1.Hook_Scope) v1.Hook_Scope {
	for _, sc := range chain {
		for _, trig := range triggers {
			if trig.Scope == sc && len(trig.Edges) == 0 {
				return sc
			}
		}
	}
	return v1.Hook_SCOPE_UNSPECIFIED
}

func firstMatchingTrigger(b hookBinding, chain []v1.Hook_Scope, candidateEdges []v1.Hook_Edge) (v1.Hook_Scope, v1.Hook_Edge) {
	for _, edge := range candidateEdges {
		for _, sc := range chain {
			for _, trig := range b.triggers {
				if trig.Scope == sc && slices.Contains(spec.EffectiveEdges(b.hook, trig), edge) {
					return sc, edge
				}
			}
		}
	}
	return v1.Hook_SCOPE_UNSPECIFIED, v1.Hook_EDGE_UNSPECIFIED
}

func clampExitTimeout(stopSec int32, count int) time.Duration {
	if stopSec <= 0 {
		stopSec = 10
	}
	if count < 1 {
		count = 1
	}
	timeout := time.Duration(stopSec)*time.Duration(count)*time.Second + 30*time.Second
	if timeout < defaultScopedExitTimeout {
		return defaultScopedExitTimeout
	}
	return timeout
}

func scopedExitTimeout(h *v1.Hook, plan *v1.Plan) time.Duration {
	if bg := h.GetActionBackgroundCommand(); bg != nil {
		return clampExitTimeout(bg.StopTimeoutSeconds, 1)
	}
	d := h.GetActionDockerLifecycle()
	if d == nil {
		return defaultScopedExitTimeout
	}
	count := len(d.Containers)
	if count == 0 && plan != nil {
		count = len(plan.GetDocker().GetContainers())
	}
	return clampExitTimeout(d.StopTimeoutSeconds, count)
}
