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

func TestValidateHook(t *testing.T) {
	cmdAction := &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}}
	hcAction := &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}}
	edgAction := &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}}
	whAction := &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}}
	flowBracket := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}
	backupBracket := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}}
	bkEnter := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}

	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
		check   func(t *testing.T, h *v1.Hook)
	}{
		{"nil hook", nil, true, nil},
		{"empty hook", &v1.Hook{}, false, nil},
		{"unknown on_error", &v1.Hook{OnError: v1.Hook_OnError(999)}, true, nil},
		{"legacy actionDocker rejected", &v1.Hook{Triggers: bkEnter, Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{}}}, true, nil},
		{"both conditions and triggers", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Triggers: bkEnter, Action: cmdAction}, true, nil},
		{"nil trigger", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{nil}, Action: cmdAction}, true, nil},
		{"unspecified scope", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_UNSPECIFIED}}, Action: cmdAction}, true, nil},
		{"unspecified edge", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_UNSPECIFIED}}}, Action: cmdAction}, true, nil},
		{"unknown numeric scope", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_Scope(999)}}, Action: cmdAction}, true, nil},
		{"unknown numeric edge", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_Edge(999)}}}, Action: cmdAction}, true, nil},
		{"bracket valid", &v1.Hook{Triggers: flowBracket, Action: hcAction}, false, nil},
		{"bracket rejects explicit edges", &v1.Hook{Triggers: bkEnter, Action: hcAction}, true, nil},
		{"bracket rejects SCOPE_TASK", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}}, Action: hcAction}, true, nil},
		{"bracket rejects legacy conditions", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Action: hcAction}, true, nil},
		{"bracket rejects multiple triggers", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}, {Scope: v1.Hook_SCOPE_TASK_BACKUP}}, Action: hcAction}, true, nil},
		{"edges mode requires edges", &v1.Hook{Triggers: flowBracket, Action: edgAction}, true, nil},
		{"edges mode valid", &v1.Hook{Triggers: bkEnter, Action: edgAction}, false, nil},
		{"flexible bracket valid", &v1.Hook{Triggers: flowBracket, Action: cmdAction}, false, nil},
		{"flexible rejects SCOPE_TASK bracket", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}}, Action: cmdAction}, true, nil},
		{"command exit_command with explicit edges", &v1.Hook{Triggers: bkEnter, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}}}, true, nil},
		{"command exit_command without triggers", &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}}}, true, nil},
		{"command bracket requires script", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "  "}}}, true, nil},
		{"command bracket exit_command only", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{ExitCommand: "echo done"}}}, false, nil},
		{"background requires command", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "  "}}}, true, nil},
		{"background negative ready timeout", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", ReadyTimeoutSeconds: -1}}}, true, nil},
		{"background negative stop timeout", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", StopTimeoutSeconds: -1}}}, true, nil},
		{"background rejects explicit edges", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}}}, true, nil},
		{"background valid", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", ReadyTimeoutSeconds: 15, StopTimeoutSeconds: 5}}}, false, nil},
		{"docker lifecycle missing mode", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{}}}, true, nil},
		{"docker lifecycle unknown mode 99", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_Mode(99)}}}, true, nil},
		{"docker lifecycle negative timeout", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, StopTimeoutSeconds: -1}}}, true, nil},
		{"docker lifecycle invalid container", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, Containers: []string{"a/b"}}}}, true, nil},
		{"docker lifecycle rejects explicit edges", &v1.Hook{Triggers: bkEnter, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}}}, true, nil},
		{
			"docker lifecycle normalizes containers",
			&v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, Containers: []string{"/redis", "redis"}}}},
			false,
			func(t *testing.T, h *v1.Hook) {
				if got := h.GetActionDockerLifecycle().GetContainers(); !slices.Equal(got, []string{"redis"}) {
					t.Fatalf("containers = %v, want [redis]", got)
				}
			},
		},
		{"proto-only webhook legacy conditions", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END}, Action: whAction}, false, nil},
		{"proto-only webhook rejects bracket", &v1.Hook{Triggers: flowBracket, Action: whAction}, true, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateHook(tc.hook)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.check != nil && err == nil {
				tc.check(t, tc.hook)
			}
		})
	}
}

func TestNormalizeHookAndCollapseBracketScope(t *testing.T) {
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
		if len(single.Conditions) != 0 || !IsBracketTriggers(single.Triggers) || single.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP {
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

	t.Run("non-collapsible bracket hook rejected directly by NormalizeHook", func(t *testing.T) {
		h := &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
			Action:     &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
		}
		if err := NormalizeHook(h); err == nil {
			t.Fatal("expected NormalizeHook to reject legacy conditions on actionDockerLifecycle")
		}
	})
}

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

func TestScopeEnumCompletenessAndDescriptorsCloned(t *testing.T) {
	for val, name := range v1.Hook_Scope_name {
		sc := v1.Hook_Scope(val)
		if sc == v1.Hook_SCOPE_UNSPECIFIED {
			if IsTaskScope(sc) || len(ScopeChain(sc)) != 0 {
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
			if IsTaskScope(sc) {
				t.Fatalf("SCOPE_FLOW must not match IsTaskScope")
			}
		} else if !IsTaskScope(sc) {
			t.Fatalf("IsTaskScope(%s) = false, want true", name)
		}
		if chain := ScopeChain(sc); len(chain) == 0 || chain[0] != sc {
			t.Fatalf("invalid ScopeChain(%s): %v", name, chain)
		}
	}
	if IsTaskScope(v1.Hook_Scope(999)) {
		t.Fatal("unknown numeric scope must return false")
	}

	// Descriptor lookups must return defensive clones.
	bgDesc := DescriptorForAction("actionBackgroundCommand")
	if bgDesc == nil || bgDesc.TriggerMode != v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
		t.Fatalf("DescriptorForAction(actionBackgroundCommand) = %v", bgDesc)
	}
	bgDesc.ActionName = "mutated"
	if again := DescriptorForAction("actionBackgroundCommand"); again == nil || again.ActionName != "actionBackgroundCommand" {
		t.Fatalf("DescriptorForAction did not defensively clone: %v", again)
	}
}
