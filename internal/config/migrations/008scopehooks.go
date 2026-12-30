package migrations

import (
	"slices"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"github.com/garethgeorge/backrest/internal/hook/spec"
)

var migration008ScopeHooks = func(cfg *v1.Config) error {
	for _, repo := range cfg.GetRepos() {
		if repo == nil {
			continue
		}
		repo.Hooks = migrateHookSlice(repo.Hooks)
	}
	for _, plan := range cfg.GetPlans() {
		if plan == nil {
			continue
		}
		plan.Hooks = migrateHookSlice(plan.Hooks)
	}
	return nil
}

func migrateHookSlice(hooks []*v1.Hook) []*v1.Hook {
	if len(hooks) == 0 {
		return hooks
	}

	// First pass: collapse strictly matched Docker STOP+START / PAUSE+UNPAUSE pairs
	// into a single action_docker_lifecycle hook on SCOPE_TASK_BACKUP at the start hook's index.
	consumed := make([]bool, len(hooks))
	replacements := make(map[int]*v1.Hook)

	tryMatchPartner := func(i int, startDocker *v1.Hook_Docker, startHook *v1.Hook, startOrdered, startSorted []string, endAction v1.Hook_Docker_Action, mode v1.Hook_DockerLifecycle_Mode, j int) bool {
		if consumed[j] || j == i || hooks[j] == nil {
			return false
		}
		if _, alreadyReplaced := replacements[j]; alreadyReplaced {
			return false
		}
		endHook := hooks[j]
		endDocker := endHook.GetActionDocker()
		if endDocker == nil || endDocker.Action != endAction {
			return false
		}
		if !isSingleLegacyCondition(endHook, v1.Hook_CONDITION_SNAPSHOT_END) {
			return false
		}
		// Do not silently drop an explicit non-default OnError on the end hook.
		if endHook.OnError != v1.Hook_ON_ERROR_IGNORE && endHook.OnError != startHook.OnError {
			return false
		}
		if (len(startDocker.Containers) == 0) != (len(endDocker.Containers) == 0) {
			return false
		}
		_, endSorted, endValid := normalizeContainersOrdered(endDocker.Containers)
		if !endValid || !slices.Equal(startSorted, endSorted) {
			return false
		}

		// Preserve start hook container order (stop in order, restart in reverse).
		replacements[i] = &v1.Hook{
			OnError: startHook.OnError,
			Triggers: []*v1.Hook_ScopeTrigger{
				{Scope: v1.Hook_SCOPE_TASK_BACKUP},
			},
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                mode,
					Containers:          slices.Clone(startOrdered),
					StopTimeoutSeconds:  startDocker.StopTimeoutSeconds,
					OnlyRestoreAffected: endDocker.OnlyRestoreAffected,
				},
			},
		}
		consumed[j] = true
		return true
	}

	for i, h := range hooks {
		if consumed[i] || h == nil {
			continue
		}
		startDocker := h.GetActionDocker()
		if startDocker == nil {
			continue
		}
		var endAction v1.Hook_Docker_Action
		var mode v1.Hook_DockerLifecycle_Mode
		switch startDocker.Action {
		case v1.Hook_Docker_ACTION_STOP:
			endAction = v1.Hook_Docker_ACTION_START
			mode = v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART
		case v1.Hook_Docker_ACTION_PAUSE:
			endAction = v1.Hook_Docker_ACTION_UNPAUSE
			mode = v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE
		default:
			continue
		}
		if !isSingleLegacyCondition(h, v1.Hook_CONDITION_SNAPSHOT_START) {
			continue
		}
		startOrdered, startSorted, startValid := normalizeContainersOrdered(startDocker.Containers)
		if !startValid {
			continue
		}

		matched := false
		for j := i + 1; j < len(hooks); j++ {
			if tryMatchPartner(i, startDocker, h, startOrdered, startSorted, endAction, mode, j) {
				matched = true
				break
			}
		}
		if !matched {
			for j := 0; j < i; j++ {
				if tryMatchPartner(i, startDocker, h, startOrdered, startSorted, endAction, mode, j) {
					break
				}
			}
		}
	}

	out := make([]*v1.Hook, 0, len(hooks))
	for i, h := range hooks {
		if consumed[i] {
			continue
		}
		if repl, ok := replacements[i]; ok {
			out = append(out, repl)
			continue
		}
		if h != nil && len(h.Triggers) == 0 && len(h.Conditions) > 0 {
			h.Triggers = spec.ConditionsToTriggers(h.Conditions)
			h.Conditions = nil
		}
		out = append(out, h)
	}
	return out
}

func isSingleLegacyCondition(h *v1.Hook, want v1.Hook_Condition) bool {
	if h == nil || len(h.Triggers) > 0 {
		return false
	}
	var found v1.Hook_Condition
	count := 0
	for _, c := range h.Conditions {
		if c == v1.Hook_CONDITION_UNKNOWN {
			continue
		}
		found = c
		count++
	}
	return count == 1 && found == want
}

func normalizeContainersOrdered(raw []string) (ordered []string, sorted []string, ok bool) {
	if len(raw) == 0 {
		return nil, nil, true
	}
	seen := make(map[string]struct{}, len(raw))
	ordered = make([]string, 0, len(raw))
	for _, entry := range raw {
		name := validationutil.NormalizeContainerName(entry)
		if name == "" {
			return nil, nil, false
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			ordered = append(ordered, name)
		}
	}
	sorted = slices.Clone(ordered)
	slices.Sort(sorted)
	return ordered, sorted, true
}
