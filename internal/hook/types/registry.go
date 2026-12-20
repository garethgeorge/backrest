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

type Handler interface {
	Name() string
	Execute(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error
	ActionType() reflect.Type
}

func hookLogger(logger *zap.Logger) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger
}
