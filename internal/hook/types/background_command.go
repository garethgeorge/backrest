package types

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
)

// backgroundCommandHandler starts a long-lived script on EDGE_ENTER, waits for
// readiness via inherited pipe FD 3 (BACKREST_READY_FD=3), keeps it running
// across the scope, and stops its process group on EDGE_EXIT.
type backgroundCommandHandler struct{}

var _ Validator = backgroundCommandHandler{}

func (backgroundCommandHandler) Name() string { return "background_command" }

func (backgroundCommandHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{})
}

func (backgroundCommandHandler) Descriptor() *v1.HookTypeDescriptor {
	return &v1.HookTypeDescriptor{
		ActionName:       "actionBackgroundCommand",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
		AllowedScopes:    slices.Clone(spec.ConcreteScopes),
		DefaultRepoScope: v1.Hook_SCOPE_FLOW,
		DefaultPlanScope: v1.Hook_SCOPE_FLOW,
	}
}

func (backgroundCommandHandler) Validate(h *v1.Hook) error {
	bg := h.GetActionBackgroundCommand()
	if bg == nil || strings.TrimSpace(bg.Command) == "" {
		return errors.New("action_background_command.command is required")
	}
	if bg.ReadyTimeoutSeconds < 0 {
		return errors.New("action_background_command.ready_timeout_seconds must be >= 0")
	}
	if bg.StopTimeoutSeconds < 0 {
		return errors.New("action_background_command.stop_timeout_seconds must be >= 0")
	}
	return nil
}

func init() {
	RegisterStateful(DefaultRegistry(), &backgroundCommandHandler{})
}
