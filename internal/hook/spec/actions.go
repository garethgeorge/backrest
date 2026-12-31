package spec

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"google.golang.org/protobuf/proto"
)

type actionSpec struct {
	desc      *v1.HookTypeDescriptor
	normalize func(h *v1.Hook) error
	validate  func(h *v1.Hook) error
}

func notificationDescriptor(actionName string) *v1.HookTypeDescriptor {
	return &v1.HookTypeDescriptor{
		ActionName:       actionName,
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_EDGES,
		AllowedScopes:    slices.Clone(AllScopes),
		DefaultRepoScope: v1.Hook_SCOPE_TASK_BACKUP,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
		DefaultEdges:     []v1.Hook_Edge{v1.Hook_EDGE_EXIT},
	}
}

var actionSpecsByType = map[reflect.Type]actionSpec{
	reflect.TypeOf(&v1.Hook_ActionCommand{}): {
		desc: &v1.HookTypeDescriptor{
			ActionName:       "actionCommand",
			TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE,
			AllowedScopes:    slices.Clone(AllScopes),
			DefaultRepoScope: v1.Hook_SCOPE_TASK_BACKUP,
			DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
			DefaultEdges:     []v1.Hook_Edge{v1.Hook_EDGE_ENTER},
		},
		validate: validateCommandHook,
	},
	reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}): {
		desc: &v1.HookTypeDescriptor{
			ActionName:       "actionBackgroundCommand",
			TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
			AllowedScopes:    slices.Clone(ConcreteScopes),
			DefaultRepoScope: v1.Hook_SCOPE_FLOW,
			DefaultPlanScope: v1.Hook_SCOPE_FLOW,
		},
		validate: validateBackgroundCommandHook,
	},
	reflect.TypeOf(&v1.Hook_ActionDockerLifecycle{}): {
		desc: &v1.HookTypeDescriptor{
			ActionName:  "actionDockerLifecycle",
			TriggerMode: v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
			AllowedScopes: []v1.Hook_Scope{
				v1.Hook_SCOPE_TASK_BACKUP,
				v1.Hook_SCOPE_FLOW,
				v1.Hook_SCOPE_TASK_RESTORE,
			},
			DefaultRepoScope: v1.Hook_SCOPE_FLOW,
			DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
		},
		validate: validateDockerLifecycleHook,
	},
	reflect.TypeOf(&v1.Hook_ActionHealthchecks{}): {
		desc: &v1.HookTypeDescriptor{
			ActionName:       "actionHealthchecks",
			TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
			AllowedScopes:    slices.Clone(ConcreteScopes),
			DefaultRepoScope: v1.Hook_SCOPE_FLOW,
			DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
		},
		normalize: normalizeHealthchecksHook,
	},
	reflect.TypeOf(&v1.Hook_ActionDiscord{}):  {desc: notificationDescriptor("actionDiscord")},
	reflect.TypeOf(&v1.Hook_ActionGotify{}):   {desc: notificationDescriptor("actionGotify")},
	reflect.TypeOf(&v1.Hook_ActionShoutrrr{}): {desc: notificationDescriptor("actionShoutrrr")},
	reflect.TypeOf(&v1.Hook_ActionSlack{}):    {desc: notificationDescriptor("actionSlack")},
	reflect.TypeOf(&v1.Hook_ActionTelegram{}): {desc: notificationDescriptor("actionTelegram")},
}

var actionSpecsByName = func() map[string]actionSpec {
	out := make(map[string]actionSpec, len(actionSpecsByType))
	for _, s := range actionSpecsByType {
		out[s.desc.ActionName] = s
	}
	return out
}()

func actionSpecForHook(h *v1.Hook) (actionSpec, bool) {
	if h == nil || h.Action == nil {
		return actionSpec{}, false
	}
	s, ok := actionSpecsByType[reflect.TypeOf(h.Action)]
	return s, ok
}

func cloneDesc(d *v1.HookTypeDescriptor) *v1.HookTypeDescriptor {
	if d == nil {
		return nil
	}
	return proto.Clone(d).(*v1.HookTypeDescriptor)
}

// DescriptorForActionType returns a cloned HookTypeDescriptor for a Hook.Action
// concrete wrapper type (e.g. *v1.Hook_ActionCommand), or nil if unknown.
func DescriptorForActionType(t reflect.Type) *v1.HookTypeDescriptor {
	if s, ok := actionSpecsByType[t]; ok {
		return cloneDesc(s.desc)
	}
	return nil
}

// DescriptorForAction returns a cloned HookTypeDescriptor for a protojson action
// name (e.g. "actionDockerLifecycle"), or nil if unknown.
func DescriptorForAction(actionName string) *v1.HookTypeDescriptor {
	if s, ok := actionSpecsByName[actionName]; ok {
		return cloneDesc(s.desc)
	}
	return nil
}

// DescriptorForHook returns a cloned HookTypeDescriptor for h.Action, or nil if unset or unknown.
func DescriptorForHook(h *v1.Hook) *v1.HookTypeDescriptor {
	if s, ok := actionSpecForHook(h); ok {
		return cloneDesc(s.desc)
	}
	return nil
}

// AllDescriptors returns cloned descriptors for all built-in hook actions, sorted by ActionName.
func AllDescriptors() []*v1.HookTypeDescriptor {
	out := make([]*v1.HookTypeDescriptor, 0, len(actionSpecsByType))
	for _, s := range actionSpecsByType {
		out = append(out, cloneDesc(s.desc))
	}
	slices.SortFunc(out, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	})
	return out
}

func validateCommandHook(h *v1.Hook) error {
	cmd := h.GetActionCommand()
	if cmd == nil {
		return nil
	}
	isBracket := IsBracketTriggers(EffectiveTriggers(h))
	if strings.TrimSpace(cmd.ExitCommand) != "" && !isBracket {
		return errors.New("action_command.exit_command is only valid with bracketed triggers (empty edges)")
	}
	if isBracket && strings.TrimSpace(cmd.Command) == "" && strings.TrimSpace(cmd.ExitCommand) == "" {
		return errors.New("action_command in bracket mode requires command or exit_command")
	}
	return nil
}

func validateBackgroundCommandHook(h *v1.Hook) error {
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

func validateDockerLifecycleHook(h *v1.Hook) error {
	d := h.GetActionDockerLifecycle()
	if d == nil || d.Mode == v1.Hook_DockerLifecycle_MODE_UNSPECIFIED {
		return errors.New("action_docker_lifecycle.mode is required")
	}
	if _, ok := v1.Hook_DockerLifecycle_Mode_name[int32(d.Mode)]; !ok {
		return fmt.Errorf("action_docker_lifecycle.mode: unknown mode %v", d.Mode)
	}
	if d.StopTimeoutSeconds < 0 {
		return errors.New("action_docker_lifecycle.stop_timeout_seconds must be >= 0")
	}
	if len(d.Containers) == 0 {
		return nil
	}
	var errs []error
	seen := make(map[string]struct{}, len(d.Containers))
	normalized := make([]string, 0, len(d.Containers))
	for i, raw := range d.Containers {
		name, err := validationutil.ValidateContainerName(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("action_docker_lifecycle.containers[%d]: %w", i, err))
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		normalized = append(normalized, name)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	d.Containers = normalized
	return nil
}

func normalizeHealthchecksHook(h *v1.Hook) error {
	scope, _, err := CollapseBracketScope(ConditionsToTriggers(h.Conditions), v1.Hook_SCOPE_UNSPECIFIED)
	if err != nil {
		return err
	}
	h.Triggers = []*v1.Hook_ScopeTrigger{{Scope: scope}}
	h.Conditions = nil
	return nil
}
