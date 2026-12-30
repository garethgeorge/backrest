package spec

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"google.golang.org/protobuf/proto"
)

var (
	dockerLifecycleScopes = []v1.Hook_Scope{
		v1.Hook_SCOPE_TASK_BACKUP,
		v1.Hook_SCOPE_FLOW,
		v1.Hook_SCOPE_TASK_RESTORE,
	}
	defaultErrorEdges = []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}
)

func notificationDescriptor(actionName string) *v1.HookTypeDescriptor {
	return &v1.HookTypeDescriptor{
		ActionName:       actionName,
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_EDGES,
		AllowedScopes:    AllScopes,
		DefaultRepoScope: v1.Hook_SCOPE_TASK,
		DefaultPlanScope: v1.Hook_SCOPE_TASK,
		DefaultEdges:     defaultErrorEdges,
	}
}

var builtinDescriptors = []*v1.HookTypeDescriptor{
	{
		ActionName:       "actionCommand",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE,
		AllowedScopes:    AllScopes,
		DefaultRepoScope: v1.Hook_SCOPE_TASK_BACKUP,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
		DefaultEdges:     []v1.Hook_Edge{v1.Hook_EDGE_ENTER},
	},
	{
		ActionName:       "actionBackgroundCommand",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
		AllowedScopes:    ConcreteScopes,
		DefaultRepoScope: v1.Hook_SCOPE_FLOW,
		DefaultPlanScope: v1.Hook_SCOPE_FLOW,
	},
	notificationDescriptor("actionShoutrrr"),
	notificationDescriptor("actionDiscord"),
	notificationDescriptor("actionGotify"),
	notificationDescriptor("actionSlack"),
	{
		ActionName:       "actionHealthchecks",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
		AllowedScopes:    ConcreteScopes,
		DefaultRepoScope: v1.Hook_SCOPE_FLOW,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
	},
	notificationDescriptor("actionTelegram"),
	{
		ActionName:       "actionDockerLifecycle",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
		AllowedScopes:    dockerLifecycleScopes,
		DefaultRepoScope: v1.Hook_SCOPE_FLOW,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
	},
}

var descriptorByAction = func() map[string]*v1.HookTypeDescriptor {
	m := make(map[string]*v1.HookTypeDescriptor, len(builtinDescriptors))
	for _, d := range builtinDescriptors {
		m[d.ActionName] = d
	}
	return m
}()

// BuiltinDescriptors returns cloned HookTypeDescriptor entries for all built-in hook actions.
func BuiltinDescriptors() []*v1.HookTypeDescriptor {
	out := make([]*v1.HookTypeDescriptor, len(builtinDescriptors))
	for i, d := range builtinDescriptors {
		out[i] = proto.Clone(d).(*v1.HookTypeDescriptor)
	}
	return out
}

// DescriptorForAction returns a cloned descriptor for actionName (proto JSON oneof key), or nil if unknown.
func DescriptorForAction(actionName string) *v1.HookTypeDescriptor {
	d, ok := descriptorByAction[actionName]
	if !ok {
		return nil
	}
	return proto.Clone(d).(*v1.HookTypeDescriptor)
}

var hookActionOneof = (&v1.Hook{}).ProtoReflect().Descriptor().Oneofs().ByName("action")

// ActionJSONName returns the protojson oneof field name for h.Action, or "" if unset.
func ActionJSONName(h *v1.Hook) string {
	if h == nil {
		return ""
	}
	if fd := h.ProtoReflect().WhichOneof(hookActionOneof); fd != nil {
		return fd.JSONName()
	}
	return ""
}

// DescriptorForHook returns the descriptor for h's action, or nil for legacy/proto-only/unset actions.
func DescriptorForHook(h *v1.Hook) *v1.HookTypeDescriptor {
	return DescriptorForAction(ActionJSONName(h))
}

var healthchecksEdges = []v1.Hook_Edge{
	v1.Hook_EDGE_ENTER,
	v1.Hook_EDGE_EXIT_SUCCESS,
	v1.Hook_EDGE_EXIT_WARNING,
	v1.Hook_EDGE_EXIT_SKIPPED,
	v1.Hook_EDGE_EXIT_ERROR,
	v1.Hook_EDGE_EXIT,
}

// EffectiveEdges returns the active edges for trigger on h, expanding bracketed
// Healthchecks triggers to all lifecycle edges (not actionCommand, where omitted
// edges denote paired enter/exit bracket mode).
func EffectiveEdges(h *v1.Hook, trigger *v1.Hook_ScopeTrigger) []v1.Hook_Edge {
	if trigger == nil {
		return nil
	}
	if len(trigger.Edges) > 0 {
		return trigger.Edges
	}
	if h.GetActionHealthchecks() != nil {
		return slices.Clone(healthchecksEdges)
	}
	return nil
}

var (
	actionValidatorMu sync.RWMutex
	actionValidator   func(h *v1.Hook) error
)

// RegisterActionValidator sets the hook action validator invoked by ValidateHook
// after generic trigger/scope checks pass. Called by internal/hook/types during
// init so action-specific rules stay on the hook handlers without an import cycle.
func RegisterActionValidator(fn func(h *v1.Hook) error) {
	actionValidatorMu.Lock()
	defer actionValidatorMu.Unlock()
	actionValidator = fn
}

func currentActionValidator() func(h *v1.Hook) error {
	actionValidatorMu.RLock()
	defer actionValidatorMu.RUnlock()
	return actionValidator
}

// ValidateHook validates hook trigger exclusivity, descriptor trigger constraints,
// and delegates action-specific validation to the registered action validator.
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

	desc := descriptorByAction[ActionJSONName(h)]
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
			if h.Action != nil && len(trig.Edges) == 0 {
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

	if validate := currentActionValidator(); validate != nil {
		if err := validate(h); err != nil {
			return err
		}
	}

	return nil
}
