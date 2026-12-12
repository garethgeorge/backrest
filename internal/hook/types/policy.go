package types

import (
	"context"
	"fmt"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

type disabledHookHandler struct {
	name       string
	actionType reflect.Type
	reason     string
}

func (h *disabledHookHandler) Name() string {
	return h.name
}

func (h *disabledHookHandler) ActionType() reflect.Type {
	return h.actionType
}

func (h *disabledHookHandler) Execute(_ context.Context, _ *v1.Hook, _ interface{}, _ *zap.Logger, _ v1.Hook_Condition) error {
	return fmt.Errorf("%s", h.reason)
}

// ApplySecurityPolicy wraps or replaces hook handlers in reg according to policy.
func ApplySecurityPolicy(reg *HandlerRegistry, policy *security.Policy) {
	if reg == nil || policy == nil {
		return
	}

	if !policy.Allows(security.CapCommandHooks) {
		reg.RegisterHandler(&disabledHookHandler{
			name:       "command",
			actionType: reflect.TypeOf(&v1.Hook_ActionCommand{}),
			reason:     fmt.Sprintf("command hooks are disabled by security profile %q", policy.Profile()),
		})
	}

	if !policy.Allows(security.CapDockerWrite) {
		reg.RegisterHandler(&disabledHookHandler{
			name:       "docker",
			actionType: reflect.TypeOf(&v1.Hook_ActionDocker{}),
			reason:     fmt.Sprintf("docker lifecycle hooks are disabled by security profile %q (allow capability %q to enable)", policy.Profile(), security.CapDockerWrite),
		})
	}

	if !policy.Allows(security.CapNotificationHooks) {
		reason := fmt.Sprintf("notification hooks are disabled by security profile %q (allow capability %q to enable)", policy.Profile(), security.CapNotificationHooks)
		notificationTypes := []struct {
			name string
			typ  reflect.Type
		}{
			{"webhook", reflect.TypeOf(&v1.Hook_ActionWebhook{})},
			{"discord", reflect.TypeOf(&v1.Hook_ActionDiscord{})},
			{"gotify", reflect.TypeOf(&v1.Hook_ActionGotify{})},
			{"slack", reflect.TypeOf(&v1.Hook_ActionSlack{})},
			{"shoutrrr", reflect.TypeOf(&v1.Hook_ActionShoutrrr{})},
			{"healthchecks", reflect.TypeOf(&v1.Hook_ActionHealthchecks{})},
			{"telegram", reflect.TypeOf(&v1.Hook_ActionTelegram{})},
		}
		for _, nt := range notificationTypes {
			reg.RegisterHandler(&disabledHookHandler{
				name:       nt.name,
				actionType: nt.typ,
				reason:     reason,
			})
		}
	}
}
