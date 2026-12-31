package types

import (
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// backgroundCommandHandler starts a long-lived script on EDGE_ENTER, waits for
// readiness via inherited pipe FD 3 (BACKREST_READY_FD=3), keeps it running
// across the scope, and stops its process group on EDGE_EXIT.
type backgroundCommandHandler struct{}

func (backgroundCommandHandler) Name() string { return "background_command" }

func (backgroundCommandHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{})
}

func init() {
	DefaultRegistry().Register(&backgroundCommandHandler{})
}
