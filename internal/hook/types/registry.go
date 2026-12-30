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
	// LiveCtx is set only for LiveLogScopedHandler hooks and stays open across
	// the scope until cancelled or Exit completes.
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

// LiveLogScopedHandler is implemented by ScopedHandlers whose work continues
// running asynchronously between Enter and Exit so ScopeStack keeps a single
// OperationRunHook and its live log writer open until Exit finishes.
type LiveLogScopedHandler interface {
	ScopedHandler
	KeepOpOpenUntilExit() bool
}

// StatefulHandler pairs Enter and Exit around a scope using concrete private state S.
type StatefulHandler[S any] interface {
	Name() string
	ActionType() reflect.Type
	Descriptor() *v1.HookTypeDescriptor
	Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (S, error)
	Exit(ctx context.Context, ev EdgeEvent, hook *v1.Hook, state S) error
}

// DualHandler supports both explicit-edge stateless execution and bracketed
// enter/exit lifecycle execution for the same hook action type.
type DualHandler[S any] interface {
	Handler
	StatefulHandler[S]
}

type statefulAdapter[S any] struct {
	h StatefulHandler[S]
}

func (a *statefulAdapter[S]) Name() string                       { return a.h.Name() }
func (a *statefulAdapter[S]) ActionType() reflect.Type           { return a.h.ActionType() }
func (a *statefulAdapter[S]) Descriptor() *v1.HookTypeDescriptor { return a.h.Descriptor() }
func (a *statefulAdapter[S]) Supported() bool                    { return isHandlerSupported(a.h) }

func isHandlerSupported(h any) bool {
	if s, ok := h.(interface{ Supported() bool }); ok {
		return s.Supported()
	}
	return true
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

func (a *statefulAdapter[S]) KeepOpOpenUntilExit() bool {
	if live, ok := a.h.(interface{ KeepOpOpenUntilExit() bool }); ok {
		return live.KeepOpOpenUntilExit()
	}
	return false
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

// RegisterStateful registers h by erasing its state type S into a ScopedHandler.
func RegisterStateful[S any](r *HandlerRegistry, h StatefulHandler[S]) {
	r.RegisterScoped(&statefulAdapter[S]{h: h})
}

// RegisterDual registers h for both explicit-edge execution and paired
// bracketed enter/exit execution.
func RegisterDual[S any](r *HandlerRegistry, h DualHandler[S]) {
	at := h.ActionType()
	r.actionHandlers[at] = h
	r.scopedHandlers[at] = &statefulAdapter[S]{h: h}
}

var defaultRegistry = &HandlerRegistry{
	actionHandlers: make(map[reflect.Type]Handler),
	scopedHandlers: make(map[reflect.Type]ScopedHandler),
}

func init() {
	spec.RegisterHandlerHooks(DefaultRegistry().DescriptorForHook, DefaultRegistry().ValidateHook)
}

func DefaultRegistry() *HandlerRegistry {
	return defaultRegistry
}

type HandlerRegistry struct {
	actionHandlers map[reflect.Type]Handler
	scopedHandlers map[reflect.Type]ScopedHandler
}

// RegisterHandler registers a stateless handler with the registry.
func (r *HandlerRegistry) RegisterHandler(handler Handler) {
	at := handler.ActionType()
	delete(r.scopedHandlers, at)
	r.actionHandlers[at] = handler
}

// RegisterScoped registers a paired enter/exit handler with the registry.
func (r *HandlerRegistry) RegisterScoped(handler ScopedHandler) {
	at := handler.ActionType()
	delete(r.actionHandlers, at)
	r.scopedHandlers[at] = handler
}

// Clone returns a shallow copy of the registry so per-instance overrides do not mutate the default registry.
func (r *HandlerRegistry) Clone() *HandlerRegistry {
	cloned := &HandlerRegistry{
		actionHandlers: make(map[reflect.Type]Handler, len(r.actionHandlers)),
		scopedHandlers: make(map[reflect.Type]ScopedHandler, len(r.scopedHandlers)),
	}
	for k, v := range r.actionHandlers {
		cloned.actionHandlers[k] = v
	}
	for k, v := range r.scopedHandlers {
		cloned.scopedHandlers[k] = v
	}
	return cloned
}

func (r *HandlerRegistry) GetHandler(hook *v1.Hook) (Handler, error) {
	if hook == nil {
		return nil, fmt.Errorf("nil hook: %w", ErrHandlerNotFound)
	}
	handler, ok := r.actionHandlers[reflect.TypeOf(hook.Action)]
	if !ok {
		return nil, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	return handler, nil
}

func (r *HandlerRegistry) GetScopedHandler(hook *v1.Hook) (ScopedHandler, error) {
	if hook == nil {
		return nil, fmt.Errorf("nil hook: %w", ErrHandlerNotFound)
	}
	handler, ok := r.scopedHandlers[reflect.TypeOf(hook.Action)]
	if !ok {
		return nil, fmt.Errorf("scoped hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	return handler, nil
}

// ValidateHook delegates action-specific config validation to the registered
// handler for hook.Action when it implements Validator.
func (r *HandlerRegistry) ValidateHook(hook *v1.Hook) error {
	if hook == nil || hook.Action == nil {
		return nil
	}
	at := reflect.TypeOf(hook.Action)
	if h, ok := r.actionHandlers[at]; ok {
		if v, ok := h.(Validator); ok {
			return v.Validate(hook)
		}
		return nil
	}
	if h, ok := r.scopedHandlers[at]; ok {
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
	at := reflect.TypeOf(hook.Action)
	if h, ok := r.actionHandlers[at]; ok {
		if d := h.Descriptor(); d != nil {
			return proto.Clone(d).(*v1.HookTypeDescriptor)
		}
		return nil
	}
	if h, ok := r.scopedHandlers[at]; ok {
		if d := h.Descriptor(); d != nil {
			return proto.Clone(d).(*v1.HookTypeDescriptor)
		}
	}
	return nil
}

// Descriptors returns cloned HookTypeDescriptor entries for all supported
// registered handlers that advertise one, sorted deterministically by ActionName.
func (r *HandlerRegistry) Descriptors() []*v1.HookTypeDescriptor {
	present := make(map[string]*v1.HookTypeDescriptor, len(r.actionHandlers)+len(r.scopedHandlers))
	for _, h := range r.actionHandlers {
		if !isHandlerSupported(h) {
			continue
		}
		if d := h.Descriptor(); d != nil {
			present[d.ActionName] = proto.Clone(d).(*v1.HookTypeDescriptor)
		}
	}
	for _, h := range r.scopedHandlers {
		if !isHandlerSupported(h) {
			continue
		}
		if d := h.Descriptor(); d != nil {
			present[d.ActionName] = proto.Clone(d).(*v1.HookTypeDescriptor)
		}
	}

	out := make([]*v1.HookTypeDescriptor, 0, len(present))
	for _, d := range present {
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	})
	return out
}

// FlowRollbackHandler is an optional interface implemented by handlers with flow-scoped
// side effects that must be rolled back if a start-hook phase aborts before end hooks run.
type FlowRollbackHandler interface {
	RollbackFlow(ctx context.Context, planID string, flowID int64) error
}

func hookLogger(logger *zap.Logger) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger
}
