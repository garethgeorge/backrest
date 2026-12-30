package migrations

import (
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
)

var migration008ScopeHooks = func(cfg *v1.Config) error {
	for _, repo := range cfg.GetRepos() {
		if repo == nil {
			continue
		}
		repo.Hooks = migrateHooks(repo.Hooks, false)
	}
	for _, plan := range cfg.GetPlans() {
		if plan == nil {
			continue
		}
		plan.Hooks = migrateHooks(plan.Hooks, true)
	}
	return nil
}

func migrateHooks(hooks []*v1.Hook, collapseDockerPresets bool) []*v1.Hook {
	if len(hooks) == 0 {
		return hooks
	}
	out := make([]*v1.Hook, 0, len(hooks))
	for i := 0; i < len(hooks); i++ {
		if collapseDockerPresets && i+1 < len(hooks) {
			if merged := matchDockerPlanPresetPair(hooks[i], hooks[i+1]); merged != nil {
				out = append(out, merged)
				i++
				continue
			}
		}
		h := hooks[i]
		if h != nil && len(h.Triggers) == 0 && len(h.Conditions) > 0 {
			h.Triggers = spec.ConditionsToTriggers(h.Conditions)
			h.Conditions = nil
		}
		out = append(out, h)
	}
	return out
}

// matchDockerPlanPresetPair collapses only the exact adjacent pair shape emitted
// by the legacy DockerPlanControls preset (buildDockerLifecycleHookPair).
func matchDockerPlanPresetPair(start, end *v1.Hook) *v1.Hook {
	if start == nil || end == nil || len(start.Triggers) > 0 || len(end.Triggers) > 0 {
		return nil
	}
	if !isExactCondition(start.Conditions, v1.Hook_CONDITION_SNAPSHOT_START) ||
		!isExactCondition(end.Conditions, v1.Hook_CONDITION_SNAPSHOT_END) ||
		end.OnError != v1.Hook_ON_ERROR_IGNORE {
		return nil
	}
	sd := start.GetActionDocker()
	ed := end.GetActionDocker()
	if sd == nil || ed == nil || len(sd.Containers) > 0 || len(ed.Containers) > 0 || !ed.OnlyRestoreAffected {
		return nil
	}

	var mode v1.Hook_DockerLifecycle_Mode
	switch {
	case sd.Action == v1.Hook_Docker_ACTION_STOP && ed.Action == v1.Hook_Docker_ACTION_START:
		mode = v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART
	case sd.Action == v1.Hook_Docker_ACTION_PAUSE && ed.Action == v1.Hook_Docker_ACTION_UNPAUSE:
		mode = v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE
	default:
		return nil
	}

	return &v1.Hook{
		OnError:  start.OnError,
		Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
		Action: &v1.Hook_ActionDockerLifecycle{
			ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
				Mode:                mode,
				StopTimeoutSeconds:  sd.StopTimeoutSeconds,
				OnlyRestoreAffected: true,
			},
		},
	}
}

func isExactCondition(conds []v1.Hook_Condition, want v1.Hook_Condition) bool {
	return len(conds) == 1 && conds[0] == want
}
