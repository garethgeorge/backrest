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
	"google.golang.org/protobuf/proto"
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

// Validator may be implemented by a Handler or StatelessHandler to enforce
// action-specific config validation (and optional normalization).
type Validator interface {
	Validate(hook *v1.Hook) error
}

// Normalizer may be implemented by a Handler or StatelessHandler to handle
// action-specific legacy condition canonicalization during spec.NormalizeHook.
type Normalizer interface {
	NormalizeLegacyConditions(hook *v1.Hook) (handled bool, err error)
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
	Descriptor() *v1.HookTypeDescriptor
	Bind(hook *v1.Hook, triggers []*v1.Hook_ScopeTrigger) BoundHook
}

// StatelessHandler executes a point-in-time hook on matching edges without
// maintaining per-frame state.
type StatelessHandler interface {
	Name() string
	ActionType() reflect.Type
	Descriptor() *v1.HookTypeDescriptor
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

type statelessAdapter struct {
	h StatelessHandler
}

func (a *statelessAdapter) Name() string                       { return a.h.Name() }
func (a *statelessAdapter) ActionType() reflect.Type           { return a.h.ActionType() }
func (a *statelessAdapter) Descriptor() *v1.HookTypeDescriptor { return a.h.Descriptor() }
func (a *statelessAdapter) Supported() bool                    { return isHandlerSupported(a.h) }

func (a *statelessAdapter) Validate(hook *v1.Hook) error {
	if v, ok := a.h.(Validator); ok {
		return v.Validate(hook)
	}
	return nil
}

func (a *statelessAdapter) NormalizeLegacyConditions(hook *v1.Hook) (bool, error) {
	if n, ok := a.h.(Normalizer); ok {
		return n.NormalizeLegacyConditions(hook)
	}
	return false, nil
}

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

func hasEmptyEdges(triggers []*v1.Hook_ScopeTrigger) bool {
	for _, trig := range triggers {
		if trig != nil && len(trig.Edges) == 0 {
			return true
		}
	}
	return false
}

func positiveOrDefault(seconds int32, fallback int) int {
	if seconds <= 0 {
		return fallback
	}
	return int(seconds)
}

func cloneDescriptor(h Handler) *v1.HookTypeDescriptor {
	d := h.Descriptor()
	if d == nil {
		return nil
	}
	cloned := proto.Clone(d).(*v1.HookTypeDescriptor)
	cloned.Available = isHandlerSupported(h)
	if len(cloned.AllowedPlanScopes) == 0 {
		for _, sc := range cloned.AllowedScopes {
			if spec.IsPlanScope(sc) {
				cloned.AllowedPlanScopes = append(cloned.AllowedPlanScopes, sc)
			}
		}
	}
	return cloned
}

func notificationDescriptor(actionName string) *v1.HookTypeDescriptor {
	return &v1.HookTypeDescriptor{
		ActionName:       actionName,
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_EDGES,
		AllowedScopes:    slices.Clone(spec.AllScopes),
		DefaultRepoScope: v1.Hook_SCOPE_TASK,
		DefaultPlanScope: v1.Hook_SCOPE_TASK,
		DefaultEdges:     []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR},
	}
}

var defaultRegistry = &HandlerRegistry{
	handlers: make(map[reflect.Type]Handler),
}

func init() {
	spec.RegisterHandlerHooks(DefaultRegistry().DescriptorForHook, DefaultRegistry().NormalizeHook, DefaultRegistry().ValidateHook)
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

// NormalizeHook delegates legacy condition canonicalization to the registered
// handler for hook.Action when it implements Normalizer.
func (r *HandlerRegistry) NormalizeHook(hook *v1.Hook) (bool, error) {
	if hook == nil || hook.Action == nil {
		return false, nil
	}
	if h, ok := r.handlers[reflect.TypeOf(hook.Action)]; ok {
		if n, ok := h.(Normalizer); ok {
			return n.NormalizeLegacyConditions(hook)
		}
	}
	return false, nil
}

// ValidateHook delegates action-specific config validation to the registered
// handler for hook.Action when it implements Validator.
func (r *HandlerRegistry) ValidateHook(hook *v1.Hook) error {
	if hook == nil || hook.Action == nil {
		return nil
	}
	if h, ok := r.handlers[reflect.TypeOf(hook.Action)]; ok {
		if v, ok := h.(Validator); ok {
			return v.Validate(hook)
		}
	}
	return nil
}

// DescriptorForHook returns a cloned HookTypeDescriptor for hook.Action, or nil
// when no handler is registered or it does not advertise a descriptor.
// It ignores Supported() so config validation enforces trigger/scope rules on
// all platforms (e.g. actionBackgroundCommand on Windows).
func (r *HandlerRegistry) DescriptorForHook(hook *v1.Hook) *v1.HookTypeDescriptor {
	if hook == nil || hook.Action == nil {
		return nil
	}
	if h, ok := r.handlers[reflect.TypeOf(hook.Action)]; ok {
		return cloneDescriptor(h)
	}
	return nil
}

// Descriptors returns cloned HookTypeDescriptor entries for all registered
// handlers that advertise one (with Available set from Supported()), sorted
// deterministically by ActionName.
func (r *HandlerRegistry) Descriptors() []*v1.HookTypeDescriptor {
	out := make([]*v1.HookTypeDescriptor, 0, len(r.handlers))
	for _, h := range r.handlers {
		if cloned := cloneDescriptor(h); cloned != nil {
			out = append(out, cloned)
		}
	}
	slices.SortFunc(out, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	})
	return out
}
