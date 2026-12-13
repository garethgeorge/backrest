package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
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
	mu             sync.RWMutex
	actionHandlers map[reflect.Type]Handler
	policy         *security.Policy
}

// RegisterHandler registers a handler with the registry.
func (r *HandlerRegistry) RegisterHandler(handler Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actionHandlers[handler.ActionType()] = handler
}

// SetSecurityPolicy sets the security Policy enforced by GetHandler.
func (r *HandlerRegistry) SetSecurityPolicy(p *security.Policy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = p
}

// Clone returns a shallow copy of the registry so per-instance overrides do not mutate the default registry.
func (r *HandlerRegistry) Clone() *HandlerRegistry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cloned := &HandlerRegistry{
		actionHandlers: make(map[reflect.Type]Handler, len(r.actionHandlers)),
		policy:         r.policy,
	}
	for k, v := range r.actionHandlers {
		cloned.actionHandlers[k] = v
	}
	return cloned
}

func (r *HandlerRegistry) GetHandler(hook *v1.Hook) (Handler, error) {
	r.mu.RLock()
	handler, ok := r.actionHandlers[reflect.TypeOf(hook.Action)]
	pol := r.policy
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("hook type %T: %w", hook.Action, ErrHandlerNotFound)
	}
	if pol != nil {
		reqCap := handler.RequiredCapability()
		var policyErr error
		if reqCap == "" {
			policyErr = &security.PolicyError{
				Profile: pol.Profile(),
				Message: fmt.Sprintf("hook type %q is denied under security profile %q", handler.Name(), pol.Profile()),
				Hint:    "handlers must declare an allowed capability",
			}
		} else {
			policyErr = pol.RequireCapability(reqCap, fmt.Sprintf("%s hooks are disabled by security profile %q", handler.Name(), pol.Profile()))
		}
		if policyErr != nil {
			return &disabledHookHandler{
				name:       handler.Name(),
				actionType: handler.ActionType(),
				cap:        reqCap,
				err:        policyErr,
			}, nil
		}
	}
	return handler, nil
}

type Handler interface {
	Name() string
	Execute(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error
	ActionType() reflect.Type
	RequiredCapability() security.Capability
}

func hookLogger(logger *zap.Logger) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger
}
