package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

var ErrHandlerNotFound = errors.New("handler not found")

// EdgeEvent describes a single scope edge invocation delivered to a hook binding.
type EdgeEvent struct {
	Scope v1.Hook_Scope
	Edge  v1.Hook_Edge
	Vars  tasks.HookVars
}

// IsEnter reports whether the event represents entering a scope.
func (e EdgeEvent) IsEnter() bool {
	return e.Edge == v1.Hook_EDGE_ENTER
}

// Op represents a single OperationRunHook created lazily by a HookExecutionBinding.
type Op interface {
	Ctx() context.Context
	Finish(err error) error
}

// OpRunner lets a HookExecutionBinding lazily create hook operations.
type OpRunner interface {
	StartOp(ctx context.Context, ev EdgeEvent) (Op, error)
}

// RunOp starts an operation for ev, runs fn with its context, and finishes it.
func RunOp(ctx context.Context, ops OpRunner, ev EdgeEvent, fn func(opCtx context.Context) error) error {
	op, err := ops.StartOp(ctx, ev)
	if err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			_ = op.Finish(errors.New("hook panicked"))
		}
	}()
	err = fn(op.Ctx())
	finished = true
	return op.Finish(err)
}

// HookExecutionBinding holds per-frame execution state for a single bound hook.
type HookExecutionBinding interface {
	OnEdge(ctx context.Context, ev EdgeEvent, ops OpRunner) error
	Teardown(ctx context.Context, ev EdgeEvent, ops OpRunner) error
}

// BoundHook represents a hook resolved against the registry.
type BoundHook struct {
	Name    string
	Binding HookExecutionBinding
}

// Handler is the single interface stored in HandlerRegistry.
type Handler interface {
	Name() string
	ActionType() reflect.Type
	Bind(hook *v1.Hook, triggers []*v1.Hook_ScopeTrigger) BoundHook
}

// StatelessHandler executes a point-in-time hook on matching edges without
// maintaining per-frame state.
type StatelessHandler interface {
	Name() string
	ActionType() reflect.Type
	Execute(ctx context.Context, ev EdgeEvent, hook *v1.Hook) error
}

type statelessBinding struct {
	h    StatelessHandler
	hook *v1.Hook
}

func (b *statelessBinding) OnEdge(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	return RunOp(ctx, ops, ev, func(opCtx context.Context) error {
		return b.h.Execute(opCtx, ev, b.hook)
	})
}

func (b *statelessBinding) Teardown(context.Context, EdgeEvent, OpRunner) error {
	return nil
}

// bracketBinding runs an optional onEnter callback on EDGE_ENTER and, only if
// enter succeeded, runs an optional onExit callback on Teardown. Nil callbacks
// skip creating an OperationRunHook while preserving lifecycle state.
type bracketBinding struct {
	entered bool
	onEnter func(ctx context.Context, ev EdgeEvent) error
	onExit  func(ctx context.Context, ev EdgeEvent) error
}

func (b *bracketBinding) OnEdge(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	if !ev.IsEnter() {
		return nil
	}
	if b.onEnter != nil {
		if err := RunOp(ctx, ops, ev, func(opCtx context.Context) error {
			return b.onEnter(opCtx, ev)
		}); err != nil {
			return err
		}
	}
	b.entered = true
	return nil
}

func (b *bracketBinding) Teardown(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	if !b.entered || b.onExit == nil {
		return nil
	}
	return RunOp(ctx, ops, ev, func(opCtx context.Context) error {
		return b.onExit(opCtx, ev)
	})
}

type statelessAdapter struct {
	h StatelessHandler
}

func (a *statelessAdapter) Name() string             { return a.h.Name() }
func (a *statelessAdapter) ActionType() reflect.Type { return a.h.ActionType() }
func (a *statelessAdapter) Supported() bool          { return isHandlerSupported(a.h) }

func (a *statelessAdapter) Bind(hook *v1.Hook, _ []*v1.Hook_ScopeTrigger) BoundHook {
	return BoundHook{
		Name:    a.h.Name(),
		Binding: &statelessBinding{h: a.h, hook: hook},
	}
}

func isHandlerSupported(h any) bool {
	if s, ok := h.(interface{ Supported() bool }); ok {
		return s.Supported()
	}
	return true
}

func positiveOrDefault(seconds int32, fallback int) int {
	if seconds <= 0 {
		return fallback
	}
	return int(seconds)
}

var defaultRegistry = &HandlerRegistry{
	handlers: make(map[reflect.Type]Handler),
}

func DefaultRegistry() *HandlerRegistry {
	return defaultRegistry
}

type HandlerRegistry struct {
	handlers map[reflect.Type]Handler
}

// Register registers a handler with the registry.
func (r *HandlerRegistry) Register(handler Handler) {
	r.handlers[handler.ActionType()] = handler
}

// RegisterStateless wraps and registers a stateless edge-reactive handler.
func (r *HandlerRegistry) RegisterStateless(handler StatelessHandler) {
	r.Register(&statelessAdapter{h: handler})
}

// Clone returns a shallow copy of the registry so per-instance overrides do not mutate the default registry.
func (r *HandlerRegistry) Clone() *HandlerRegistry {
	cloned := &HandlerRegistry{
		handlers: make(map[reflect.Type]Handler, len(r.handlers)),
	}
	for k, v := range r.handlers {
		cloned.handlers[k] = v
	}
	return cloned
}

// Get returns the registered handler for hook.Action.
func (r *HandlerRegistry) Get(hook *v1.Hook) (Handler, error) {
	if hook == nil {
		return nil, fmt.Errorf("nil hook: %w", ErrHandlerNotFound)
	}
	h, ok := r.handlers[reflect.TypeOf(hook.Action)]
	if !ok {
		return nil, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	return h, nil
}

// Bind resolves hook and its triggers into a per-frame BoundHook.
func (r *HandlerRegistry) Bind(hook *v1.Hook, triggers []*v1.Hook_ScopeTrigger) (BoundHook, error) {
	h, err := r.Get(hook)
	if err != nil {
		return BoundHook{}, err
	}
	return h.Bind(hook, triggers), nil
}

// Descriptors returns cloned HookTypeDescriptor entries from internal/hook/spec
// for all registered handlers that have one (with Available overlaid from Supported()),
// sorted deterministically by ActionName.
func (r *HandlerRegistry) Descriptors() []*v1.HookTypeDescriptor {
	out := make([]*v1.HookTypeDescriptor, 0, len(r.handlers))
	for actionType, h := range r.handlers {
		d := spec.DescriptorForActionType(actionType)
		if d == nil {
			continue
		}
		d.Available = isHandlerSupported(h)
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	})
	return out
}
