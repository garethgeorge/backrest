package spec

import (
	"slices"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestConditionRoundTripAllValues(t *testing.T) {
	for val, name := range v1.Hook_Condition_name {
		cond := v1.Hook_Condition(val)
		if cond == v1.Hook_CONDITION_UNKNOWN {
			if _, _, ok := ConditionToTrigger(cond); ok {
				t.Fatalf("expected CONDITION_UNKNOWN not to map")
			}
			continue
		}
		scope, edge, ok := ConditionToTrigger(cond)
		if !ok {
			t.Fatalf("missing mapping for %s", name)
		}
		if got := TriggerToCondition(scope, edge); got != cond {
			t.Fatalf("round-trip %s -> (%v, %v) -> %v", name, scope, edge, got)
		}
		if chain := ScopeChain(scope); len(chain) == 0 || chain[0] != scope {
			t.Fatalf("invalid ScopeChain for %v: %v", scope, chain)
		}
	}
}

func TestConditionsToTriggersGroupingAndDedup(t *testing.T) {
	got := ConditionsToTriggers([]v1.Hook_Condition{
		v1.Hook_CONDITION_UNKNOWN,
		v1.Hook_CONDITION_SNAPSHOT_START,
		v1.Hook_CONDITION_PRUNE_ERROR,
		v1.Hook_CONDITION_SNAPSHOT_START,
		v1.Hook_CONDITION_SNAPSHOT_END,
		v1.Hook_CONDITION_ANY_ERROR,
	})
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	if got[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || !slices.Equal(got[0].Edges, []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT}) {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].Scope != v1.Hook_SCOPE_TASK_PRUNE || !slices.Equal(got[1].Edges, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}) {
		t.Fatalf("got[1] = %+v", got[1])
	}
	if got[2].Scope != v1.Hook_SCOPE_TASK || !slices.Equal(got[2].Edges, []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}) {
		t.Fatalf("got[2] = %+v", got[2])
	}
}

func syntheticDescriptorLookup(h *v1.Hook) *v1.HookTypeDescriptor {
	switch ActionJSONName(h) {
	case "actionDockerLifecycle", "actionHealthchecks":
		return &v1.HookTypeDescriptor{
			ActionName:    ActionJSONName(h),
			TriggerMode:   v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
			AllowedScopes: ConcreteScopes,
		}
	case "actionCommand":
		return &v1.HookTypeDescriptor{
			ActionName:    "actionCommand",
			TriggerMode:   v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE,
			AllowedScopes: AllScopes,
		}
	case "actionDiscord":
		return &v1.HookTypeDescriptor{
			ActionName:    "actionDiscord",
			TriggerMode:   v1.HookTypeDescriptor_TRIGGER_MODE_EDGES,
			AllowedScopes: AllScopes,
		}
	default:
		return nil
	}
}

func syntheticHealthchecksNormalizer(h *v1.Hook) (bool, error) {
	if h.GetActionHealthchecks() == nil {
		return false, nil
	}
	scope, _, err := CollapseBracketScope(ConditionsToTriggers(h.Conditions), v1.Hook_SCOPE_UNSPECIFIED)
	if err != nil {
		return true, err
	}
	h.Triggers = []*v1.Hook_ScopeTrigger{{Scope: scope}}
	h.Conditions = nil
	return true, nil
}

func TestValidateHook(t *testing.T) {
	prevLookup, prevNormalize, prevValidate := currentHandlerHooks()
	t.Cleanup(func() { RegisterHandlerHooks(prevLookup, prevNormalize, prevValidate) })
	RegisterHandlerHooks(syntheticDescriptorLookup, syntheticHealthchecksNormalizer, nil)

	cmdAction := &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}}
	hcAction := &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}}
	edgAction := &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}}
	whAction := &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}}
	bkEnter := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}

	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
	}{
		{"nil hook", nil, true},
		{"empty hook", &v1.Hook{}, false},
		{"unknown on_error", &v1.Hook{OnError: v1.Hook_OnError(999)}, true},
		{"legacy actionDocker rejected", &v1.Hook{Triggers: bkEnter, Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{}}}, true},
		{"both conditions and triggers", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Triggers: bkEnter, Action: cmdAction}, true},
		{"nil trigger", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{nil}, Action: cmdAction}, true},
		{"unspecified scope", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_UNSPECIFIED}}, Action: cmdAction}, true},
		{"unspecified edge", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_UNSPECIFIED}}}, Action: cmdAction}, true},
		{"unknown numeric scope", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_Scope(999)}}, Action: cmdAction}, true},
		{"unknown numeric edge", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_Edge(999)}}}, Action: cmdAction}, true},
		{"bracket valid", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}, Action: hcAction}, false},
		{"bracket rejects explicit edges", &v1.Hook{Triggers: bkEnter, Action: hcAction}, true},
		{"bracket rejects SCOPE_TASK", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}}, Action: hcAction}, true},
		{"bracket rejects legacy conditions", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Action: hcAction}, true},
		{"bracket rejects multiple triggers", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}, {Scope: v1.Hook_SCOPE_TASK_BACKUP}}, Action: hcAction}, true},
		{"edges mode requires edges", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}, Action: edgAction}, true},
		{"edges mode valid", &v1.Hook{Triggers: bkEnter, Action: edgAction}, false},
		{"flexible bracket valid", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}, Action: cmdAction}, false},
		{"flexible rejects SCOPE_TASK bracket", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}}, Action: cmdAction}, true},
		{"proto-only webhook legacy conditions", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END}, Action: whAction}, false},
		{"proto-only webhook rejects bracket", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}, Action: whAction}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateHook(tc.hook); (err != nil) != tc.wantErr {
				t.Fatalf("ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestNormalizeHookAndCollapseBracketScope(t *testing.T) {
	prevLookup, prevNormalize, prevValidate := currentHandlerHooks()
	t.Cleanup(func() { RegisterHandlerHooks(prevLookup, prevNormalize, prevValidate) })
	RegisterHandlerHooks(syntheticDescriptorLookup, syntheticHealthchecksNormalizer, nil)

	t.Run("converts lossless conditions and clears field", func(t *testing.T) {
		h := &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_ERROR},
			Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}},
		}
		if err := NormalizeHook(h); err != nil {
			t.Fatalf("NormalizeHook: %v", err)
		}
		if len(h.Conditions) != 0 || len(h.Triggers) != 1 || h.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP {
			t.Fatalf("unexpected normalized hook: %+v", h)
		}
	})

	t.Run("rejects CONDITION_UNKNOWN and mixed conditions+triggers", func(t *testing.T) {
		if err := NormalizeHook(&v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_UNKNOWN}}); err == nil {
			t.Fatal("expected error for CONDITION_UNKNOWN")
		}
		if err := NormalizeHook(&v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
			Triggers:   []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
		}); err == nil {
			t.Fatal("expected error for both conditions and triggers")
		}
	})

	t.Run("healthchecks single scope collapses cleanly, multi/wildcard errors without fallback", func(t *testing.T) {
		single := &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SUCCESS},
			Action:     &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}},
		}
		if err := NormalizeHook(single); err != nil {
			t.Fatalf("NormalizeHook(single HC): %v", err)
		}
		if len(single.Conditions) != 0 || len(single.Triggers) != 1 || single.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(single.Triggers[0].Edges) != 0 {
			t.Fatalf("unexpected normalized HC: %+v", single)
		}

		ambig := &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_PRUNE_ERROR},
			Action:     &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}},
		}
		if err := NormalizeHook(ambig); err == nil {
			t.Fatal("expected error for multi-scope healthchecks conditions")
		}

		sc, usedFallback, err := CollapseBracketScope(ConditionsToTriggers(ambig.Conditions), v1.Hook_SCOPE_FLOW)
		if err != nil || !usedFallback || sc != v1.Hook_SCOPE_FLOW {
			t.Fatalf("CollapseBracketScope = (%v, %v, %v), want (SCOPE_FLOW, true, nil)", sc, usedFallback, err)
		}
	})

	t.Run("non-healthchecks bracket hook retains conditions for ValidateHook rejection", func(t *testing.T) {
		h := &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
			Action:     &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
		}
		if err := NormalizeHook(h); err != nil {
			t.Fatalf("NormalizeHook should defer bracket rejection to ValidateHook: %v", err)
		}
		if len(h.Conditions) == 0 {
			t.Fatal("expected conditions retained for ValidateHook")
		}
		if err := ValidateHook(h); err == nil {
			t.Fatal("expected ValidateHook to reject legacy conditions on actionDockerLifecycle")
		}
	})
}

func TestValidateHookDelegatesToActionValidator(t *testing.T) {
	prevLookup, prevNormalize, prevValidate := currentHandlerHooks()
	t.Cleanup(func() { RegisterHandlerHooks(prevLookup, prevNormalize, prevValidate) })

	called := 0
	var retErr error
	RegisterHandlerHooks(syntheticDescriptorLookup, syntheticHealthchecksNormalizer, func(*v1.Hook) error {
		called++
		return retErr
	})

	bad := &v1.Hook{
		Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}},
		Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{}},
	}
	if err := ValidateHook(bad); err == nil {
		t.Fatal("expected generic trigger validation error")
	}
	if called != 0 {
		t.Fatalf("action validator called %d times on invalid triggers, want 0", called)
	}

	good := &v1.Hook{
		Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
		Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "true"}},
	}
	if err := ValidateHook(good); err != nil {
		t.Fatalf("unexpected ValidateHook error: %v", err)
	}
	if called != 1 {
		t.Fatalf("action validator called %d times, want 1", called)
	}

	retErr = errSentinel{}
	if err := ValidateHook(good); err != retErr {
		t.Fatalf("ValidateHook() err = %v, want %v", err, retErr)
	}
	if called != 2 {
		t.Fatalf("action validator called %d times, want 2", called)
	}
}

type errSentinel struct{}

func (errSentinel) Error() string { return "sentinel" }

func TestActionJSONName(t *testing.T) {
	if got := ActionJSONName(nil); got != "" {
		t.Fatalf("ActionJSONName(nil) = %q, want empty", got)
	}
	if got := ActionJSONName(&v1.Hook{}); got != "" {
		t.Fatalf("ActionJSONName(unset) = %q, want empty", got)
	}
	cases := []struct {
		hook *v1.Hook
		want string
	}{
		{&v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{}}}, "actionCommand"},
		{&v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{}}}, "actionBackgroundCommand"},
		{&v1.Hook{Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{}}}, "actionDocker"},
		{&v1.Hook{Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{}}}, "actionDockerLifecycle"},
	}
	for _, tc := range cases {
		if got := ActionJSONName(tc.hook); got != tc.want {
			t.Errorf("ActionJSONName() = %q, want %q", got, tc.want)
		}
	}
}

func TestScopeAndEdgeEnumCompleteness(t *testing.T) {
	for val, name := range v1.Hook_Scope_name {
		sc := v1.Hook_Scope(val)
		if sc == v1.Hook_SCOPE_UNSPECIFIED {
			if IsTaskScope(sc) || IsPlanScope(sc) || len(ScopeChain(sc)) != 0 {
				t.Fatalf("SCOPE_UNSPECIFIED must not match scope helpers")
			}
			continue
		}
		if !slices.Contains(AllScopes, sc) {
			t.Fatalf("AllScopes missing %s", name)
		}
		if sc == v1.Hook_SCOPE_TASK {
			if slices.Contains(ConcreteScopes, sc) {
				t.Fatalf("ConcreteScopes must exclude wildcard %s", name)
			}
		} else if !slices.Contains(ConcreteScopes, sc) {
			t.Fatalf("ConcreteScopes missing %s", name)
		}
		if sc == v1.Hook_SCOPE_FLOW {
			if IsTaskScope(sc) || !IsPlanScope(sc) {
				t.Fatalf("SCOPE_FLOW: IsTaskScope=%v IsPlanScope=%v", IsTaskScope(sc), IsPlanScope(sc))
			}
		} else if !IsTaskScope(sc) {
			t.Fatalf("IsTaskScope(%s) = false, want true", name)
		}
		wantPlan := sc != v1.Hook_SCOPE_TASK_PRUNE && sc != v1.Hook_SCOPE_TASK_CHECK
		if got := IsPlanScope(sc); got != wantPlan {
			t.Fatalf("IsPlanScope(%s) = %v, want %v", name, got, wantPlan)
		}
		if chain := ScopeChain(sc); len(chain) == 0 || chain[0] != sc {
			t.Fatalf("invalid ScopeChain(%s): %v", name, chain)
		}
	}
	if IsTaskScope(v1.Hook_Scope(999)) || IsPlanScope(v1.Hook_Scope(999)) {
		t.Fatal("unknown numeric scope must return false")
	}
	for val, name := range v1.Hook_Edge_name {
		e := v1.Hook_Edge(val)
		if e == v1.Hook_EDGE_UNSPECIFIED {
			continue
		}
		if !slices.Contains(AllEdges, e) {
			t.Fatalf("AllEdges missing %s", name)
		}
	}
}
