package spec

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

var (
	handlerHooksMu       sync.RWMutex
	handlerDescLookup    func(h *v1.Hook) *v1.HookTypeDescriptor
	handlerActionChecker func(h *v1.Hook) error
)

// RegisterHandlerHooks registers the descriptor lookup and action validator
// invoked by ValidateHook. Called by internal/hook/types during init so
// hook metadata and action-specific rules live on the handlers without an
// import cycle.
func RegisterHandlerHooks(lookup func(h *v1.Hook) *v1.HookTypeDescriptor, validate func(h *v1.Hook) error) {
	handlerHooksMu.Lock()
	defer handlerHooksMu.Unlock()
	handlerDescLookup = lookup
	handlerActionChecker = validate
}

func currentHandlerHooks() (func(h *v1.Hook) *v1.HookTypeDescriptor, func(h *v1.Hook) error) {
	handlerHooksMu.RLock()
	defer handlerHooksMu.RUnlock()
	return handlerDescLookup, handlerActionChecker
}

// NormalizeHook canonicalizes legacy hook.Conditions into hook.Triggers in place
// so config boundaries (SetConfig, sync, external configs) do not persist raw
// deprecated conditions that the WebUI cannot display.
// Non-Healthchecks BRACKET hooks retain Conditions so ValidateHook rejects them.
func NormalizeHook(h *v1.Hook) error {
	if h == nil || len(h.Conditions) == 0 {
		return nil
	}
	if len(h.Triggers) > 0 {
		return errors.New("cannot set both deprecated conditions and triggers")
	}
	for _, cond := range h.Conditions {
		if _, _, ok := ConditionToTrigger(cond); !ok {
			return fmt.Errorf("unknown or unsupported hook condition %v", cond)
		}
	}
	triggers := ConditionsToTriggers(h.Conditions)
	if h.GetActionHealthchecks() != nil {
		scope, _, err := CollapseHealthchecksScope(triggers, v1.Hook_SCOPE_UNSPECIFIED)
		if err != nil {
			return err
		}
		h.Triggers = []*v1.Hook_ScopeTrigger{{Scope: scope}}
		h.Conditions = nil
		return nil
	}
	lookup, _ := currentHandlerHooks()
	if lookup != nil {
		if desc := lookup(h); desc != nil && desc.TriggerMode == v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
			return nil
		}
	}
	h.Triggers = triggers
	h.Conditions = nil
	return nil
}

// ValidateHook validates hook trigger exclusivity, descriptor trigger constraints,
// and delegates action-specific validation to the registered handler hooks.
// Proto-only action_webhook is accepted without a descriptor.
func ValidateHook(h *v1.Hook) error {
	if h == nil {
		return errors.New("hook must not be null")
	}
	if h.GetActionDocker() != nil {
		return errors.New("legacy action_docker is no longer supported; use action_docker_lifecycle instead")
	}
	if _, ok := v1.Hook_OnError_name[int32(h.OnError)]; !ok {
		return fmt.Errorf("unknown on_error policy %v", h.OnError)
	}

	if len(h.Conditions) > 0 && len(h.Triggers) > 0 {
		return errors.New("cannot set both deprecated conditions and triggers")
	}

	lookup, validate := currentHandlerHooks()
	var desc *v1.HookTypeDescriptor
	if lookup != nil {
		desc = lookup(h)
	}
	if len(h.Conditions) > 0 && desc != nil && desc.TriggerMode == v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
		return fmt.Errorf("%s cannot use deprecated conditions; use triggers instead", desc.ActionName)
	}

	triggers := EffectiveTriggers(h)
	hasBracket := false

	for i, trig := range triggers {
		if trig == nil {
			return fmt.Errorf("triggers[%d] must not be null", i)
		}
		if trig.Scope == v1.Hook_SCOPE_UNSPECIFIED {
			return fmt.Errorf("triggers[%d].scope is required", i)
		}
		for j, e := range trig.Edges {
			if e == v1.Hook_EDGE_UNSPECIFIED {
				return fmt.Errorf("triggers[%d].edges[%d] must not be EDGE_UNSPECIFIED", i, j)
			}
		}

		if len(trig.Edges) == 0 {
			hasBracket = true
		}

		if desc == nil {
			// Proto-only action_webhook is always an explicit-edge hook.
			if lookup != nil && h.Action != nil && len(trig.Edges) == 0 {
				return fmt.Errorf("triggers[%d].edges is required for %s", i, ActionJSONName(h))
			}
			continue
		}
		if !slices.Contains(desc.AllowedScopes, trig.Scope) {
			return fmt.Errorf("triggers[%d].scope %v is not supported for %s", i, trig.Scope, desc.ActionName)
		}
		switch desc.TriggerMode {
		case v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET:
			if len(trig.Edges) > 0 {
				return fmt.Errorf("triggers[%d] for %s must omit edges (bracketed lifecycle hook)", i, desc.ActionName)
			}
		case v1.HookTypeDescriptor_TRIGGER_MODE_EDGES:
			if len(trig.Edges) == 0 {
				return fmt.Errorf("triggers[%d].edges is required for %s", i, desc.ActionName)
			}
		case v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE:
			if len(trig.Edges) == 0 && trig.Scope == v1.Hook_SCOPE_TASK {
				return fmt.Errorf("triggers[%d].scope SCOPE_TASK requires explicit edges for %s", i, desc.ActionName)
			}
		}
	}

	if hasBracket && len(triggers) > 1 {
		return errors.New("bracketed triggers (empty edges) must specify a single scope")
	}

	if validate != nil {
		if err := validate(h); err != nil {
			return err
		}
	}

	return nil
}
