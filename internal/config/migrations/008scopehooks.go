package migrations

import (
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"go.uber.org/zap"
)

var migration008ScopeHooks = func(cfg *v1.Config) error {
	for _, repo := range cfg.GetRepos() {
		if repo == nil {
			continue
		}
		repo.Hooks = migrateHooks(repo.Hooks, "repo/"+repo.Id, v1.Hook_SCOPE_FLOW)
	}
	for _, plan := range cfg.GetPlans() {
		if plan == nil {
			continue
		}
		plan.Hooks = migrateHooks(plan.Hooks, "plan/"+plan.Id, v1.Hook_SCOPE_TASK_BACKUP)
	}
	return nil
}

func migrateHooks(hooks []*v1.Hook, owner string, defaultScope v1.Hook_Scope) []*v1.Hook {
	if len(hooks) == 0 {
		return hooks
	}
	consumed := make([]bool, len(hooks))
	out := make([]*v1.Hook, 0, len(hooks))

	for i, h := range hooks {
		if consumed[i] {
			continue
		}
		d := h.GetActionDocker()
		if h == nil || d == nil {
			if h != nil && h.GetActionHealthchecks() != nil {
				migrateHealthchecksHook(h, owner, i, defaultScope)
			} else if h != nil && len(h.Triggers) == 0 && len(h.Conditions) > 0 {
				h.Triggers = spec.ConditionsToTriggers(h.Conditions)
				h.Conditions = nil
			}
			out = append(out, h)
			continue
		}

		key := normalizedContainerKey(d.Containers)
		var (
			pairAction v1.Hook_Docker_Action
			mode       v1.Hook_DockerLifecycle_Mode
			isStart    bool
		)
		switch d.Action {
		case v1.Hook_Docker_ACTION_STOP:
			pairAction, mode, isStart = v1.Hook_Docker_ACTION_START, v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, true
		case v1.Hook_Docker_ACTION_PAUSE:
			pairAction, mode, isStart = v1.Hook_Docker_ACTION_UNPAUSE, v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE, true
		case v1.Hook_Docker_ACTION_START:
			pairAction, mode, isStart = v1.Hook_Docker_ACTION_STOP, v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, false
		case v1.Hook_Docker_ACTION_UNPAUSE:
			pairAction, mode, isStart = v1.Hook_Docker_ACTION_PAUSE, v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE, false
		default:
			zap.S().Warnf("migration v8: dropping legacy action_docker hook %s[%d] with action %v", owner, i, d.Action)
			continue
		}

		matchIdx := -1
		for j := i + 1; j < len(hooks); j++ {
			if consumed[j] {
				continue
			}
			other := hooks[j].GetActionDocker()
			if other != nil && other.Action == pairAction && normalizedContainerKey(other.Containers) == key {
				matchIdx = j
				break
			}
		}
		if matchIdx == -1 {
			zap.S().Warnf("migration v8: dropping unpaired legacy action_docker hook %s[%d] (action=%v, containers=%v)", owner, i, d.Action, d.Containers)
			continue
		}

		consumed[matchIdx] = true
		startHook, endHook := h, hooks[matchIdx]
		if !isStart {
			startHook, endHook = hooks[matchIdx], h
		}
		sd, ed := startHook.GetActionDocker(), endHook.GetActionDocker()
		out = append(out, &v1.Hook{
			OnError:  startHook.OnError,
			Triggers: []*v1.Hook_ScopeTrigger{{Scope: dockerLifecycleScope(startHook, defaultScope)}},
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                mode,
					Containers:          sd.Containers,
					StopTimeoutSeconds:  sd.StopTimeoutSeconds,
					OnlyRestoreAffected: ed.OnlyRestoreAffected,
				},
			},
		})
	}
	return out
}

func normalizedContainerKey(containers []string) string {
	if len(containers) == 0 {
		return ""
	}
	norm := make([]string, 0, len(containers))
	for _, c := range containers {
		norm = append(norm, validationutil.NormalizeContainerName(c))
	}
	slices.Sort(norm)
	return strings.Join(norm, "\x00")
}

func dockerLifecycleScope(h *v1.Hook, defaultScope v1.Hook_Scope) v1.Hook_Scope {
	for _, trig := range spec.EffectiveTriggers(h) {
		if trig == nil {
			continue
		}
		switch trig.Scope {
		case v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_SCOPE_FLOW, v1.Hook_SCOPE_TASK_RESTORE:
			return trig.Scope
		}
	}
	return defaultScope
}

func migrateHealthchecksHook(h *v1.Hook, owner string, idx int, defaultScope v1.Hook_Scope) {
	if len(h.Conditions) == 0 &&
		len(h.Triggers) == 1 &&
		h.Triggers[0] != nil &&
		len(h.Triggers[0].Edges) == 0 &&
		h.Triggers[0].Scope != v1.Hook_SCOPE_UNSPECIFIED &&
		h.Triggers[0].Scope != v1.Hook_SCOPE_TASK {
		return
	}

	triggers := spec.EffectiveTriggers(h)
	var concrete []v1.Hook_Scope
	hasWildcard := false
	for _, trig := range triggers {
		if trig == nil || trig.Scope == v1.Hook_SCOPE_UNSPECIFIED {
			continue
		}
		if trig.Scope == v1.Hook_SCOPE_TASK {
			hasWildcard = true
			continue
		}
		if !slices.Contains(concrete, trig.Scope) {
			concrete = append(concrete, trig.Scope)
		}
	}

	scope := defaultScope
	if !hasWildcard && len(concrete) == 1 {
		scope = concrete[0]
	} else if len(triggers) > 0 {
		zap.S().Warnf("migration v8: collapsing healthchecks hook %s[%d] onto bracket scope %v", owner, idx, defaultScope)
	}

	h.Triggers = []*v1.Hook_ScopeTrigger{{Scope: scope}}
	h.Conditions = nil
}
