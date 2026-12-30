package spec

import (
	"errors"
	"slices"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// AllScopes lists every defined non-unspecified hook scope in display order.
var AllScopes = []v1.Hook_Scope{
	v1.Hook_SCOPE_FLOW,
	v1.Hook_SCOPE_TASK,
	v1.Hook_SCOPE_TASK_BACKUP,
	v1.Hook_SCOPE_TASK_FORGET,
	v1.Hook_SCOPE_TASK_PRUNE,
	v1.Hook_SCOPE_TASK_CHECK,
	v1.Hook_SCOPE_TASK_RESTORE,
}

// AllEdges lists every defined non-unspecified lifecycle edge in display order.
var AllEdges = []v1.Hook_Edge{
	v1.Hook_EDGE_ENTER,
	v1.Hook_EDGE_EXIT_SUCCESS,
	v1.Hook_EDGE_EXIT_WARNING,
	v1.Hook_EDGE_EXIT_SKIPPED,
	v1.Hook_EDGE_EXIT_ERROR,
	v1.Hook_EDGE_EXIT,
}

// ConcreteScopes lists scopes representing a single execution unit (excluding wildcard SCOPE_TASK).
var ConcreteScopes = []v1.Hook_Scope{
	v1.Hook_SCOPE_FLOW,
	v1.Hook_SCOPE_TASK_BACKUP,
	v1.Hook_SCOPE_TASK_FORGET,
	v1.Hook_SCOPE_TASK_PRUNE,
	v1.Hook_SCOPE_TASK_CHECK,
	v1.Hook_SCOPE_TASK_RESTORE,
}

type triggerPair struct {
	scope v1.Hook_Scope
	edge  v1.Hook_Edge
}

var conditionToTriggerMap = map[v1.Hook_Condition]triggerPair{
	v1.Hook_CONDITION_ANY_ERROR:        {v1.Hook_SCOPE_TASK, v1.Hook_EDGE_EXIT_ERROR},
	v1.Hook_CONDITION_SNAPSHOT_START:   {v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_EDGE_ENTER},
	v1.Hook_CONDITION_SNAPSHOT_END:     {v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_EDGE_EXIT},
	v1.Hook_CONDITION_SNAPSHOT_ERROR:   {v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_EDGE_EXIT_ERROR},
	v1.Hook_CONDITION_SNAPSHOT_WARNING: {v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_EDGE_EXIT_WARNING},
	v1.Hook_CONDITION_SNAPSHOT_SUCCESS: {v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_EDGE_EXIT_SUCCESS},
	v1.Hook_CONDITION_SNAPSHOT_SKIPPED: {v1.Hook_SCOPE_TASK_BACKUP, v1.Hook_EDGE_EXIT_SKIPPED},
	v1.Hook_CONDITION_PRUNE_START:      {v1.Hook_SCOPE_TASK_PRUNE, v1.Hook_EDGE_ENTER},
	v1.Hook_CONDITION_PRUNE_ERROR:      {v1.Hook_SCOPE_TASK_PRUNE, v1.Hook_EDGE_EXIT_ERROR},
	v1.Hook_CONDITION_PRUNE_SUCCESS:    {v1.Hook_SCOPE_TASK_PRUNE, v1.Hook_EDGE_EXIT_SUCCESS},
	v1.Hook_CONDITION_CHECK_START:      {v1.Hook_SCOPE_TASK_CHECK, v1.Hook_EDGE_ENTER},
	v1.Hook_CONDITION_CHECK_ERROR:      {v1.Hook_SCOPE_TASK_CHECK, v1.Hook_EDGE_EXIT_ERROR},
	v1.Hook_CONDITION_CHECK_SUCCESS:    {v1.Hook_SCOPE_TASK_CHECK, v1.Hook_EDGE_EXIT_SUCCESS},
	v1.Hook_CONDITION_FORGET_START:     {v1.Hook_SCOPE_TASK_FORGET, v1.Hook_EDGE_ENTER},
	v1.Hook_CONDITION_FORGET_ERROR:     {v1.Hook_SCOPE_TASK_FORGET, v1.Hook_EDGE_EXIT_ERROR},
	v1.Hook_CONDITION_FORGET_SUCCESS:   {v1.Hook_SCOPE_TASK_FORGET, v1.Hook_EDGE_EXIT_SUCCESS},
}

var triggerToConditionMap = func() map[triggerPair]v1.Hook_Condition {
	out := make(map[triggerPair]v1.Hook_Condition, len(conditionToTriggerMap))
	for cond, pair := range conditionToTriggerMap {
		out[pair] = cond
	}
	return out
}()

// ScopeChain returns the specialization chain for scope, ordered from most specific to most general.
func ScopeChain(scope v1.Hook_Scope) []v1.Hook_Scope {
	if scope == v1.Hook_SCOPE_FLOW || scope == v1.Hook_SCOPE_TASK {
		return []v1.Hook_Scope{scope}
	}
	if IsTaskScope(scope) {
		return []v1.Hook_Scope{scope, v1.Hook_SCOPE_TASK}
	}
	return nil
}

// IsTaskScope reports whether scope is SCOPE_TASK or any SCOPE_TASK_* subscope.
func IsTaskScope(scope v1.Hook_Scope) bool {
	return scope == v1.Hook_SCOPE_TASK ||
		scope == v1.Hook_SCOPE_TASK_BACKUP ||
		scope == v1.Hook_SCOPE_TASK_FORGET ||
		scope == v1.Hook_SCOPE_TASK_PRUNE ||
		scope == v1.Hook_SCOPE_TASK_CHECK ||
		scope == v1.Hook_SCOPE_TASK_RESTORE
}

// CollapseHealthchecksScope resolves triggers onto a single concrete bracket scope.
// When triggers contain multiple concrete scopes or wildcard SCOPE_TASK, fallbackScope
// is returned (with usedFallback=true) if non-unspecified; otherwise an error is returned.
func CollapseHealthchecksScope(triggers []*v1.Hook_ScopeTrigger, fallbackScope v1.Hook_Scope) (scope v1.Hook_Scope, usedFallback bool, err error) {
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
	if !hasWildcard && len(concrete) == 1 {
		return concrete[0], false, nil
	}
	if fallbackScope != v1.Hook_SCOPE_UNSPECIFIED {
		return fallbackScope, len(triggers) > 0, nil
	}
	return v1.Hook_SCOPE_UNSPECIFIED, false, errors.New("actionHealthchecks legacy conditions span multiple scopes or wildcard; migrate to a single bracket trigger")
}

// ConditionsToTriggers losslessly maps legacy Hook.Condition values into grouped,
// deduplicated ScopeTrigger entries while dropping CONDITION_UNKNOWN.
func ConditionsToTriggers(conditions []v1.Hook_Condition) []*v1.Hook_ScopeTrigger {
	var out []*v1.Hook_ScopeTrigger
	byScope := make(map[v1.Hook_Scope]*v1.Hook_ScopeTrigger)
	for _, cond := range conditions {
		pair, ok := conditionToTriggerMap[cond]
		if !ok {
			continue
		}
		trig := byScope[pair.scope]
		if trig == nil {
			trig = &v1.Hook_ScopeTrigger{Scope: pair.scope}
			byScope[pair.scope] = trig
			out = append(out, trig)
		}
		if !slices.Contains(trig.Edges, pair.edge) {
			trig.Edges = append(trig.Edges, pair.edge)
		}
	}
	return out
}

// ConditionToTrigger converts a single legacy Hook.Condition to its equivalent (Scope, Edge).
func ConditionToTrigger(cond v1.Hook_Condition) (v1.Hook_Scope, v1.Hook_Edge, bool) {
	pair, ok := conditionToTriggerMap[cond]
	if !ok {
		return v1.Hook_SCOPE_UNSPECIFIED, v1.Hook_EDGE_UNSPECIFIED, false
	}
	return pair.scope, pair.edge, true
}

// TriggerToCondition returns the legacy Hook.Condition equivalent of (scope, edge),
// or CONDITION_UNKNOWN if none exists.
func TriggerToCondition(scope v1.Hook_Scope, edge v1.Hook_Edge) v1.Hook_Condition {
	if cond, ok := triggerToConditionMap[triggerPair{scope: scope, edge: edge}]; ok {
		return cond
	}
	return v1.Hook_CONDITION_UNKNOWN
}

// EffectiveTriggers returns hook.Triggers when populated, otherwise derives
// triggers from deprecated hook.Conditions.
func EffectiveTriggers(hook *v1.Hook) []*v1.Hook_ScopeTrigger {
	if hook == nil {
		return nil
	}
	if len(hook.Triggers) > 0 {
		return hook.Triggers
	}
	if len(hook.Conditions) > 0 {
		return ConditionsToTriggers(hook.Conditions)
	}
	return nil
}

// TaskTypeScope maps a Backrest task type string (tasks.TaskType*) to its leaf
// scope and whether it participates in SCOPE_FLOW and/or a task scope.
// Internal housekeeping and unknown task types return (SCOPE_UNSPECIFIED, false, false).
func TaskTypeScope(taskType string) (scope v1.Hook_Scope, hasFlow bool, hasTask bool) {
	switch taskType {
	case "backup":
		return v1.Hook_SCOPE_TASK_BACKUP, true, true
	case "forget", "scheduled_forget":
		return v1.Hook_SCOPE_TASK_FORGET, true, true
	case "prune":
		return v1.Hook_SCOPE_TASK_PRUNE, true, true
	case "check":
		return v1.Hook_SCOPE_TASK_CHECK, true, true
	case "restore":
		return v1.Hook_SCOPE_TASK_RESTORE, true, true
	case "forget_snapshot", "index_snapshots", "stats", "unlock", "initialize":
		return v1.Hook_SCOPE_TASK, true, true
	case "run_command":
		return v1.Hook_SCOPE_TASK, false, true
	default:
		// Includes internal housekeeping tasks ("collect_garbage", "hook") and unknown task types.
		return v1.Hook_SCOPE_UNSPECIFIED, false, false
	}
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
