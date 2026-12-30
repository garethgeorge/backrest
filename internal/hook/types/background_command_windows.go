//go:build windows

package types

import (
	"context"
	"errors"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

type backgroundCommandHandler struct{}

func (backgroundCommandHandler) Name() string { return "background_command" }

func (backgroundCommandHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{})
}

// Descriptor returns nil on Windows so BackrestUI.GetCapabilities hides
// actionBackgroundCommand (BACKREST_READY_FD requires Unix pipe inheritance).
func (backgroundCommandHandler) Descriptor() *v1.HookTypeDescriptor { return nil }

func (backgroundCommandHandler) KeepOpOpenUntilExit() bool { return false }

func (backgroundCommandHandler) Enter(context.Context, EdgeEvent, *v1.Hook) (struct{}, error) {
	return struct{}{}, errors.New("background command hooks are not supported on Windows")
}

func (backgroundCommandHandler) Exit(context.Context, EdgeEvent, *v1.Hook, struct{}) error {
	return nil
}

func init() {
	RegisterStateful(DefaultRegistry(), &backgroundCommandHandler{})
}
