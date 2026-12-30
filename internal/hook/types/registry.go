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
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var ErrHandlerNotFound = errors.New("handler not found")

// EdgeEvent describes a single scope edge invocation delivered to a hook handler.
type EdgeEvent struct {
	Scope  v1.Hook_Scope
	Edge   v1.Hook_Edge
	Vars   tasks.HookVars
	Logger *zap.Logger
	// LiveCtx is set only for live-op scoped hooks and stays open across the
	// scope until cancelled or Exit completes.
	LiveCtx context.Context
}

// Validator may be implemented by a Handler, ScopedHandler, or StatefulHandler
// to enforce action-specific config validation (and optional normalization).
type Validator interface {
	Validate(hook *v1.Hook) error
}

// Handler executes a stateless point-in-time hook on matching edges.
type Handler interface {
	Name() string
	ActionType() reflect.Type
	Descriptor() *v1.HookTypeDescriptor
	Execute(ctx context.Context, ev EdgeEvent, hook *v1.Hook) error
}

// ExitFunc unwinds resources acquired by a ScopedHandler on EDGE_ENTER.
type ExitFunc func(ctx context.Context, ev EdgeEvent) error

// ScopedHandler is the type-erased internal interface for paired enter/exit hooks.
type ScopedHandler interface {
	Name() string
	ActionType() reflect.Type
	Descriptor() *v1.HookTypeDescriptor
	Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (ExitFunc, error)
}

// StatefulHandler pairs Enter and Exit around a scope using concrete private state S.
type StatefulHandler[S any] interface {
	Name() string
	ActionType() reflect.Type
	Descriptor() *v1.HookTypeDescriptor
	Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (S, error)
	Exit(ctx context.Context, ev EdgeEvent, hook *v1.Hook, state S) error
}

// BoundHook represents a hook resolved against the registry and its triggers
// into either a paired Phase 1/2a lifecycle hook or an edge-reactive hook.
type BoundHook struct {
	Name     string
	Paired   bool
	LiveOp   bool
	Enter    func(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (ExitFunc, error)
	Execute  func(ctx context.Context, ev EdgeEvent, hook *v1.Hook) error
	Triggers []*v1.Hook_ScopeTrigger
}

type statefulAdapter[S any] struct {
	h StatefulHandler[S]
}

func (a *statefulAdapter[S]) Name() string                       { return a.h.Name() }
func (a *statefulAdapter[S]) ActionType() reflect.Type           { return a.h.ActionType() }
func (a *statefulAdapter[S]) Descriptor() *v1.HookTypeDescriptor { return a.h.Descriptor() }
func (a *statefulAdapter[S]) Supported() bool                    { return isHandlerSupported(a.h) }

func (a *statefulAdapter[S]) KeepOpOpenUntilExit() bool {
	return isLiveOpHandler(a.h)
}

func (a *statefulAdapter[S]) Validate(hook *v1.Hook) error {
	if v, ok := a.h.(Validator); ok {
		return v.Validate(hook)
	}
	return nil
}

func (a *statefulAdapter[S]) Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (ExitFunc, error) {
	state, err := a.h.Enter(ctx, ev, hook)
	if err != nil {
		return nil, err
	}
	return func(exitCtx context.Context, exitEv EdgeEvent) error {
		return a.h.Exit(exitCtx, exitEv, hook, state)
	}, nil
}

func isHandlerSupported(h any) bool {
	if s, ok := h.(interface{ Supported() bool }); ok {
		return s.Supported()
	}
	return true
}

func isLiveOpHandler(h any) bool {
	if l, ok := h.(interface{ KeepOpOpenUntilExit() bool }); ok {
		return l.KeepOpOpenUntilExit()
	}
	return false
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

type registeredEntry struct {
	name      string
	desc      func() *v1.HookTypeDescriptor
	supported bool
	liveOp    bool
	validator Validator
	action    Handler
	scoped    ScopedHandler
}

func newEntry(meta interface {
	Name() string
	Descriptor() *v1.HookTypeDescriptor
}, action Handler, scoped ScopedHandler) *registeredEntry {
	e := &registeredEntry{
		name:      meta.Name(),
		desc:      meta.Descriptor,
		supported: isHandlerSupported(meta),
		liveOp:    scoped != nil && isLiveOpHandler(scoped),
		action:    action,
		scoped:    scoped,
	}
	if v, ok := meta.(Validator); ok {
		e.validator = v
	}
	return e
}

// RegisterStateful registers h by erasing its state type S into a ScopedHandler.
func RegisterStateful[S any](r *HandlerRegistry, h StatefulHandler[S]) {
	r.RegisterScoped(&statefulAdapter[S]{h: h})
}

var defaultRegistry = &HandlerRegistry{
	handlers: make(map[reflect.Type]*registeredEntry),
}

func init() {
	spec.RegisterHandlerHooks(DefaultRegistry().DescriptorForHook, DefaultRegistry().ValidateHook)
}

func DefaultRegistry() *HandlerRegistry {
	return defaultRegistry
}

type HandlerRegistry struct {
	handlers map[reflect.Type]*registeredEntry
}

// RegisterHandler registers a stateless handler with the registry.
func (r *HandlerRegistry) RegisterHandler(handler Handler) {
	r.handlers[handler.ActionType()] = newEntry(handler, handler, nil)
}

// RegisterScoped registers a paired enter/exit handler with the registry.
func (r *HandlerRegistry) RegisterScoped(handler ScopedHandler) {
	r.handlers[handler.ActionType()] = newEntry(handler, nil, handler)
}

// RegisterDualHandler registers a handler supporting both explicit-edge
// stateless execution and paired bracketed enter/exit execution.
func (r *HandlerRegistry) RegisterDualHandler(handler interface {
	Handler
	ScopedHandler
}) {
	r.handlers[handler.ActionType()] = newEntry(handler, handler, handler)
}

// Clone returns a shallow copy of the registry so per-instance overrides do not mutate the default registry.
func (r *HandlerRegistry) Clone() *HandlerRegistry {
	cloned := &HandlerRegistry{
		handlers: make(map[reflect.Type]*registeredEntry, len(r.handlers)),
	}
	for k, v := range r.handlers {
		cloned.handlers[k] = v
	}
	return cloned
}

func (r *HandlerRegistry) GetHandler(hook *v1.Hook) (Handler, error) {
	if hook == nil {
		return nil, fmt.Errorf("nil hook: %w", ErrHandlerNotFound)
	}
	entry, ok := r.handlers[reflect.TypeOf(hook.Action)]
	if !ok || entry.action == nil {
		return nil, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	return entry.action, nil
}

func (r *HandlerRegistry) GetScopedHandler(hook *v1.Hook) (ScopedHandler, error) {
	if hook == nil {
		return nil, fmt.Errorf("nil hook: %w", ErrHandlerNotFound)
	}
	entry, ok := r.handlers[reflect.TypeOf(hook.Action)]
	if !ok || entry.scoped == nil {
		return nil, fmt.Errorf("scoped hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	return entry.scoped, nil
}

// Bind resolves hook and its triggers into a paired or edge-reactive BoundHook.
// Edge-reactive hooks declared with TRIGGER_MODE_BRACKET automatically expand
// empty edges to spec.AllEdges so Phase 2b outcome hooks require no action-specific checks.
func (r *HandlerRegistry) Bind(hook *v1.Hook, triggers []*v1.Hook_ScopeTrigger) (BoundHook, error) {
	if hook == nil {
		return BoundHook{}, fmt.Errorf("nil hook: %w", ErrHandlerNotFound)
	}
	entry, ok := r.handlers[reflect.TypeOf(hook.Action)]
	if !ok {
		return BoundHook{}, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	if entry.scoped != nil && (hasBracketTriggers(triggers) || entry.action == nil) {
		return BoundHook{
			Name:     entry.name,
			Paired:   true,
			LiveOp:   entry.liveOp,
			Enter:    entry.scoped.Enter,
			Triggers: triggers,
		}, nil
	}
	if entry.action != nil {
		resolved := triggers
		if d := entry.desc(); d != nil && d.TriggerMode == v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
			resolved = make([]*v1.Hook_ScopeTrigger, 0, len(triggers))
			for _, trig := range triggers {
				if trig == nil {
					continue
				}
				if len(trig.Edges) == 0 {
					resolved = append(resolved, &v1.Hook_ScopeTrigger{
						Scope: trig.Scope,
						Edges: slices.Clone(spec.AllEdges),
					})
					continue
				}
				resolved = append(resolved, trig)
			}
		}
		return BoundHook{
			Name:     entry.name,
			Execute:  entry.action.Execute,
			Triggers: resolved,
		}, nil
	}
	return BoundHook{}, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
}

func hasBracketTriggers(triggers []*v1.Hook_ScopeTrigger) bool {
	for _, trig := range triggers {
		if trig != nil && len(trig.Edges) == 0 {
			return true
		}
	}
	return false
}

// ValidateHook delegates action-specific config validation to the registered
// handler for hook.Action when it implements Validator.
func (r *HandlerRegistry) ValidateHook(hook *v1.Hook) error {
	if hook == nil || hook.Action == nil {
		return nil
	}
	if entry, ok := r.handlers[reflect.TypeOf(hook.Action)]; ok && entry.validator != nil {
		return entry.validator.Validate(hook)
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
	if entry, ok := r.handlers[reflect.TypeOf(hook.Action)]; ok {
		if d := entry.desc(); d != nil {
			cloned := proto.Clone(d).(*v1.HookTypeDescriptor)
			cloned.Available = entry.supported
			return cloned
		}
	}
	return nil
}

// Descriptors returns cloned HookTypeDescriptor entries for all registered
// handlers that advertise one (with Available set from Supported()), sorted
// deterministically by ActionName.
func (r *HandlerRegistry) Descriptors() []*v1.HookTypeDescriptor {
	out := make([]*v1.HookTypeDescriptor, 0, len(r.handlers))
	for _, entry := range r.handlers {
		if d := entry.desc(); d != nil {
			cloned := proto.Clone(d).(*v1.HookTypeDescriptor)
			cloned.Available = entry.supported
			out = append(out, cloned)
		}
	}
	slices.SortFunc(out, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	})
	return out
}

func hookLogger(logger *zap.Logger) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger
}
