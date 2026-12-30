package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var ErrHandlerNotFound = errors.New("handler not found")

// LegacyDockerFlowState holds ephemeral per-flow container state solely for
// legacy unpaired Hook.ActionDocker STOP/START and PAUSE/UNPAUSE hooks.
// Owned by the active FlowRunner and discarded when the flow ends.
type LegacyDockerFlowState struct {
	mu      sync.Mutex
	stopped []string
	paused  []string
}

func (s *LegacyDockerFlowState) record(stopped bool, refs []string) {
	if s == nil || len(refs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if stopped {
		s.stopped = append(s.stopped, refs...)
	} else {
		s.paused = append(s.paused, refs...)
	}
}

func (s *LegacyDockerFlowState) pop(stopped bool) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if stopped {
		out = s.stopped
		s.stopped = nil
	} else {
		out = s.paused
		s.paused = nil
	}
	return out
}

// EdgeEvent describes a single scope edge invocation delivered to a hook handler.
type EdgeEvent struct {
	Scope             v1.Hook_Scope
	Edge              v1.Hook_Edge
	Vars              tasks.HookVars
	Logger            *zap.Logger
	LegacyDockerState *LegacyDockerFlowState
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
	spec.RegisterActionValidator(DefaultRegistry().ValidateHook)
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

// Descriptors returns cloned HookTypeDescriptor entries for all registered handlers
// that advertise one, ordered to match spec.BuiltinDescriptors(), with any extra
// handlers sorted deterministically by ActionName.
func (r *HandlerRegistry) Descriptors() []*v1.HookTypeDescriptor {
	present := make(map[string]*v1.HookTypeDescriptor, len(r.actionHandlers)+len(r.scopedHandlers))
	for _, h := range r.actionHandlers {
		if d := h.Descriptor(); d != nil {
			present[d.ActionName] = proto.Clone(d).(*v1.HookTypeDescriptor)
		}
	}
	for _, h := range r.scopedHandlers {
		if d := h.Descriptor(); d != nil {
			present[d.ActionName] = proto.Clone(d).(*v1.HookTypeDescriptor)
		}
	}

	var out []*v1.HookTypeDescriptor
	for _, builtin := range spec.BuiltinDescriptors() {
		if d, ok := present[builtin.ActionName]; ok {
			out = append(out, d)
			delete(present, builtin.ActionName)
		}
	}
	if len(present) > 0 {
		extras := make([]string, 0, len(present))
		for name := range present {
			extras = append(extras, name)
		}
		slices.Sort(extras)
		for _, name := range extras {
			out = append(out, present[name])
		}
	}
	return out
}

func hookLogger(logger *zap.Logger) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger
}
