package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"go.uber.org/zap"
)

var ErrHandlerNotFound = errors.New("handler not found")

// defaultRegistry is the default handler registry.
var defaultRegistry = &HandlerRegistry{
	actionHandlers: make(map[reflect.Type]Handler),
}

func DefaultRegistry() *HandlerRegistry {
	return defaultRegistry
}

type HandlerRegistry struct {
	actionHandlers map[reflect.Type]Handler
}

// RegisterHandler registers a handler with the registry.
func (r *HandlerRegistry) RegisterHandler(handler Handler) {
	r.actionHandlers[handler.ActionType()] = handler
}

// Clone returns a shallow copy of the registry so per-instance overrides do not mutate the default registry.
func (r *HandlerRegistry) Clone() *HandlerRegistry {
	cloned := &HandlerRegistry{
		actionHandlers: make(map[reflect.Type]Handler, len(r.actionHandlers)),
	}
	for k, v := range r.actionHandlers {
		cloned.actionHandlers[k] = v
	}
	return cloned
}

func (r *HandlerRegistry) GetHandler(hook *v1.Hook) (Handler, error) {
	handler, ok := r.actionHandlers[reflect.TypeOf(hook.Action)]
	if !ok {
		return nil, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	return handler, nil
}

// RollbackFlow invokes RollbackFlow on every registered handler implementing FlowRollbackHandler.
func (r *HandlerRegistry) RollbackFlow(ctx context.Context, planID string, flowID int64) error {
	if r == nil || flowID == 0 {
		return nil
	}
	var errs []error
	for _, h := range r.actionHandlers {
		if rh, ok := h.(FlowRollbackHandler); ok {
			if err := rh.RollbackFlow(ctx, planID, flowID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

type Handler interface {
	Name() string
	Execute(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error
	ActionType() reflect.Type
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
