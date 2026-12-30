//go:build windows

package types

import (
	"context"
	"errors"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// Supported returns false on Windows so BackrestUI.GetCapabilities omits
// actionBackgroundCommand (BACKREST_READY_FD requires Unix pipe inheritance)
// while keeping Descriptor available for config validation.
func (backgroundCommandHandler) Supported() bool { return false }

func (backgroundCommandHandler) KeepOpOpenUntilExit() bool { return false }

func (backgroundCommandHandler) Enter(context.Context, EdgeEvent, *v1.Hook) (struct{}, error) {
	return struct{}{}, errors.New("background command hooks are not supported on Windows")
}

func (backgroundCommandHandler) Exit(context.Context, EdgeEvent, *v1.Hook, struct{}) error {
	return nil
}
