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

func (h backgroundCommandHandler) Bind(hook *v1.Hook, triggers []*v1.Hook_ScopeTrigger) BoundHook {
	return BoundHook{
		Name:     h.Name(),
		Triggers: enterOnlyTriggers(triggers),
		Binding:  &statelessBinding{h: h, hook: hook},
	}
}

func (backgroundCommandHandler) Execute(context.Context, EdgeEvent, *v1.Hook) error {
	return errors.New("background command hooks are not supported on Windows")
}
