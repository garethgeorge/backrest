//go:build windows

package types

import (
	"context"
	"errors"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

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
