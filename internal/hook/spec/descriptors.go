package spec

import (
	"errors"
	"fmt"
	"slices"
	"strings"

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
		AllowedEdges:     AllEdges,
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
		AllowedEdges:     AllEdges,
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
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE,
		AllowedScopes:    AllScopes,
		DefaultRepoScope: v1.Hook_SCOPE_FLOW,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
		AllowedEdges:     AllEdges,
		DefaultEdges:     AllEdges,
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

// ActionName returns the protojson oneof field name for h.Action, or "" if unset.
func ActionName(h *v1.Hook) string {
	if h == nil || h.Action == nil {
		return ""
	}
	switch h.Action.(type) {
	case *v1.Hook_ActionCommand:
		return "actionCommand"
	case *v1.Hook_ActionBackgroundCommand:
		return "actionBackgroundCommand"
	case *v1.Hook_ActionWebhook:
		return "actionWebhook"
	case *v1.Hook_ActionDiscord:
		return "actionDiscord"
	case *v1.Hook_ActionGotify:
		return "actionGotify"
	case *v1.Hook_ActionSlack:
		return "actionSlack"
	case *v1.Hook_ActionShoutrrr:
		return "actionShoutrrr"
	case *v1.Hook_ActionHealthchecks:
		return "actionHealthchecks"
	case *v1.Hook_ActionTelegram:
		return "actionTelegram"
	case *v1.Hook_ActionDocker:
		return "actionDocker"
	case *v1.Hook_ActionDockerLifecycle:
		return "actionDockerLifecycle"
	default:
		return ""
	}
}

// DescriptorForHook returns the descriptor for h's action, or nil for legacy/proto-only/unset actions.
func DescriptorForHook(h *v1.Hook) *v1.HookTypeDescriptor {
	return DescriptorForAction(ActionName(h))
}

// EffectiveEdges returns the active edges for trigger on h, expanding default bracketed
// edges for Healthchecks when trigger.Edges is omitted (not for actionCommand, where
// omitted edges denote paired enter/exit bracket mode).
func EffectiveEdges(h *v1.Hook, trigger *v1.Hook_ScopeTrigger) []v1.Hook_Edge {
	if trigger == nil {
		return nil
	}
	if len(trigger.Edges) > 0 {
		return trigger.Edges
	}
	if h.GetActionHealthchecks() != nil {
		if d := descriptorByAction["actionHealthchecks"]; d != nil && len(d.DefaultEdges) > 0 {
			return slices.Clone(d.DefaultEdges)
		}
	}
	return nil
}

// ValidateHook validates hook trigger exclusivity, on_error enum, action-specific
// required fields (except container name normalization, handled in config), and
// descriptor constraints. Legacy action_docker and proto-only action_webhook are
// accepted without a descriptor.
func ValidateHook(h *v1.Hook) error {
	if h == nil {
		return errors.New("hook must not be null")
	}

	if len(h.Conditions) > 0 && len(h.Triggers) > 0 {
		return errors.New("cannot set both deprecated conditions and triggers")
	}
	if _, ok := v1.Hook_OnError_name[int32(h.OnError)]; !ok {
		return fmt.Errorf("unknown on_error policy %v", h.OnError)
	}

	switch a := h.Action.(type) {
	case *v1.Hook_ActionDocker:
		d := a.ActionDocker
		if d == nil || d.Action == v1.Hook_Docker_ACTION_UNKNOWN {
			return errors.New("action_docker.action is required")
		}
		if _, ok := v1.Hook_Docker_Action_name[int32(d.Action)]; !ok {
			return fmt.Errorf("action_docker.action %v is invalid", d.Action)
		}
		if d.StopTimeoutSeconds < 0 {
			return errors.New("action_docker.stop_timeout_seconds must be >= 0")
		}
	case *v1.Hook_ActionDockerLifecycle:
		d := a.ActionDockerLifecycle
		if d == nil || d.Mode == v1.Hook_DockerLifecycle_MODE_UNSPECIFIED {
			return errors.New("action_docker_lifecycle.mode is required")
		}
		if _, ok := v1.Hook_DockerLifecycle_Mode_name[int32(d.Mode)]; !ok {
			return fmt.Errorf("action_docker_lifecycle.mode %v is invalid", d.Mode)
		}
		if d.StopTimeoutSeconds < 0 {
			return errors.New("action_docker_lifecycle.stop_timeout_seconds must be >= 0")
		}
	case *v1.Hook_ActionBackgroundCommand:
		bg := a.ActionBackgroundCommand
		if bg == nil || strings.TrimSpace(bg.Command) == "" {
			return errors.New("action_background_command.command is required")
		}
		if bg.ReadyTimeoutSeconds < 0 {
			return errors.New("action_background_command.ready_timeout_seconds must be >= 0")
		}
		if bg.StopTimeoutSeconds < 0 {
			return errors.New("action_background_command.stop_timeout_seconds must be >= 0")
		}
	}

	desc := descriptorByAction[ActionName(h)]
	for i, c := range h.Conditions {
		if _, ok := v1.Hook_Condition_name[int32(c)]; !ok {
			return fmt.Errorf("conditions[%d] %v is invalid", i, c)
		}
	}
	if len(h.Conditions) > 0 && desc != nil && desc.TriggerMode == v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
		return fmt.Errorf("%s cannot use deprecated conditions; use triggers instead", desc.ActionName)
	}

	triggers := EffectiveTriggers(h)

	hasBracketFlow := false
	hasBracketTask := false
	hasBracketTrigger := false
	hasExplicitTrigger := false
	seenScopes := make(map[v1.Hook_Scope]struct{}, len(triggers))

	for i, trig := range triggers {
		if trig == nil {
			return fmt.Errorf("triggers[%d] must not be null", i)
		}
		if trig.Scope == v1.Hook_SCOPE_UNSPECIFIED {
			return fmt.Errorf("triggers[%d].scope is required", i)
		}
		if _, ok := v1.Hook_Scope_name[int32(trig.Scope)]; !ok {
			return fmt.Errorf("triggers[%d].scope %v is invalid", i, trig.Scope)
		}
		if _, dup := seenScopes[trig.Scope]; dup {
			return fmt.Errorf("triggers[%d].scope %v is duplicated", i, trig.Scope)
		}
		seenScopes[trig.Scope] = struct{}{}

		seenEdges := make(map[v1.Hook_Edge]struct{}, len(trig.Edges))
		for j, e := range trig.Edges {
			if e == v1.Hook_EDGE_UNSPECIFIED {
				return fmt.Errorf("triggers[%d].edges[%d] must not be EDGE_UNSPECIFIED", i, j)
			}
			if _, ok := v1.Hook_Edge_name[int32(e)]; !ok {
				return fmt.Errorf("triggers[%d].edges[%d] %v is invalid", i, j, e)
			}
			if _, dup := seenEdges[e]; dup {
				return fmt.Errorf("triggers[%d].edges[%d] %v is duplicated", i, j, e)
			}
			seenEdges[e] = struct{}{}
		}

		if len(trig.Edges) == 0 {
			hasBracketTrigger = true
			if trig.Scope == v1.Hook_SCOPE_FLOW {
				hasBracketFlow = true
			} else if IsTaskScope(trig.Scope) {
				hasBracketTask = true
			}
		} else {
			hasExplicitTrigger = true
		}

		if desc == nil {
			// Legacy action_docker and proto-only action_webhook are always explicit-edge hooks.
			if h.Action != nil && len(trig.Edges) == 0 {
				return fmt.Errorf("triggers[%d].edges is required for %s", i, ActionName(h))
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
		if desc.TriggerMode != v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
			for j, e := range trig.Edges {
				if !slices.Contains(desc.AllowedEdges, e) {
					return fmt.Errorf("triggers[%d].edges[%d] %v is not supported for %s", i, j, e, desc.ActionName)
				}
			}
		}
	}

	if hasBracketFlow && hasBracketTask {
		return errors.New("bracketed triggers cannot combine SCOPE_FLOW with a task scope on the same hook")
	}
	if desc != nil && desc.TriggerMode == v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE && hasBracketTrigger && hasExplicitTrigger {
		return fmt.Errorf("%s cannot mix bracketed (empty edges) and explicit-edge triggers on the same hook", desc.ActionName)
	}
	if cmd := h.GetActionCommand(); cmd != nil {
		if strings.TrimSpace(cmd.ExitCommand) != "" && (len(h.Conditions) > 0 || !hasBracketTrigger) {
			return errors.New("action_command.exit_command is only valid with bracketed triggers (empty edges)")
		}
		if hasBracketTrigger && strings.TrimSpace(cmd.Command) == "" && strings.TrimSpace(cmd.ExitCommand) == "" {
			return errors.New("action_command in bracket mode requires command or exit_command")
		}
	}

	return nil
}
