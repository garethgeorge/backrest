package types

import (
	"context"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

type disabledHookHandler struct {
	name       string
	actionType reflect.Type
	cap        security.Capability
	err        error
}

func (h *disabledHookHandler) Name() string {
	return h.name
}

func (h *disabledHookHandler) ActionType() reflect.Type {
	return h.actionType
}

func (h *disabledHookHandler) RequiredCapability() security.Capability {
	return h.cap
}

func (h *disabledHookHandler) Execute(_ context.Context, _ *v1.Hook, _ interface{}, _ *zap.Logger, _ v1.Hook_Condition) error {
	return h.err
}

// ApplySecurityPolicy enforces policy on all handlers resolved through reg.
func ApplySecurityPolicy(reg *HandlerRegistry, policy *security.Policy) {
	if reg == nil {
		return
	}
	reg.SetSecurityPolicy(policy)
}
