//go:build windows

package types

import (
	"context"
	"errors"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// Supported returns false on Windows so BackrestUI.GetCapabilities reports
// Available: false for actionBackgroundCommand (BACKREST_READY_FD requires Unix
// pipe inheritance) while keeping spec metadata available for config validation.
func (backgroundCommandHandler) Supported() bool { return false }

func (h backgroundCommandHandler) Bind(_ *v1.Hook, _ []*v1.Hook_ScopeTrigger) BoundHook {
	return BoundHook{
		Name:    h.Name(),
		Binding: unsupportedBackgroundCommandBinding{},
	}
}

type unsupportedBackgroundCommandBinding struct{}

func (unsupportedBackgroundCommandBinding) OnEdge(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	if !ev.IsEnter() {
		return nil
	}
	return RunOp(ctx, ops, ev, func(context.Context) error {
		return errors.New("background command hooks are not supported on Windows")
	})
}

func (unsupportedBackgroundCommandBinding) Teardown(context.Context, EdgeEvent, OpRunner) error {
	return nil
}
