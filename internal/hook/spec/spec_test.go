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

func TestTaskTypeScopeAllKnownTypes(t *testing.T) {
	cases := []struct {
		taskType string
		scope    v1.Hook_Scope
		hasFlow  bool
		hasTask  bool
	}{
		{"backup", v1.Hook_SCOPE_TASK_BACKUP, true, true},
		{"forget", v1.Hook_SCOPE_TASK_FORGET, true, true},
		{"scheduled_forget", v1.Hook_SCOPE_TASK_FORGET, true, true},
		{"prune", v1.Hook_SCOPE_TASK_PRUNE, true, true},
		{"check", v1.Hook_SCOPE_TASK_CHECK, true, true},
		{"restore", v1.Hook_SCOPE_TASK_RESTORE, true, true},
		{"forget_snapshot", v1.Hook_SCOPE_TASK, true, true},
		{"index_snapshots", v1.Hook_SCOPE_TASK, true, true},
		{"stats", v1.Hook_SCOPE_TASK, true, true},
		{"unlock", v1.Hook_SCOPE_TASK, true, true},
		{"initialize", v1.Hook_SCOPE_TASK, true, true},
		{"run_command", v1.Hook_SCOPE_TASK, false, true},
		{"collect_garbage", v1.Hook_SCOPE_UNSPECIFIED, false, false},
		{"hook", v1.Hook_SCOPE_UNSPECIFIED, false, false},
		{"unknown_test_task", v1.Hook_SCOPE_UNSPECIFIED, false, false},
	}
	for _, tc := range cases {
		scope, hasFlow, hasTask := TaskTypeScope(tc.taskType)
		if scope != tc.scope || hasFlow != tc.hasFlow || hasTask != tc.hasTask {
			t.Errorf("TaskTypeScope(%q) = (%v, %v, %v), want (%v, %v, %v)",
				tc.taskType, scope, hasFlow, hasTask, tc.scope, tc.hasFlow, tc.hasTask)
		}
	}
}

func TestValidateHook(t *testing.T) {
	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
	}{
		{
			name: "nil hook",
			hook: nil,
			wantErr: true,
		},
		{
			name: "empty hook allowed",
			hook: &v1.Hook{},
		},
		{
			name: "legacy webhook allowed",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
				Action:     &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}},
			},
		},
		{
			name: "both conditions and triggers rejected",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Triggers:   []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
			},
			wantErr: true,
		},
		{
			name: "unknown on_error rejected",
			hook: &v1.Hook{
				OnError: v1.Hook_OnError(999),
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle valid bracket",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
		},
		{
			name: "docker lifecycle rejects explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle rejects wildcard SCOPE_TASK",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle rejects FLOW plus TASK_BACKUP",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{
					{Scope: v1.Hook_SCOPE_FLOW},
					{Scope: v1.Hook_SCOPE_TASK_BACKUP},
				},
				Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle rejects negative timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, StopTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "command explicit edges valid",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
			},
		},
		{
			name: "command bracket mode valid",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "mount /mnt", ExitCommand: "umount /mnt"}},
			},
		},
		{
			name: "command rejects exit_command with explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command rejects exit_command with legacy conditions",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command rejects exit_command with unknown condition or empty triggers",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_UNKNOWN},
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command rejects exit_command without triggers",
			hook: &v1.Hook{
				Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command bracket mode requires at least one script",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "  ", ExitCommand: ""}},
			},
			wantErr: true,
		},
		{
			name: "command rejects SCOPE_TASK in bracket mode",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "background command requires command",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "  "}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects negative ready timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "rclone serve restic", ReadyTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects negative stop timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "rclone serve restic", StopTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "rclone serve restic"}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects legacy conditions",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action:     &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "rclone serve restic"}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects SCOPE_TASK",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "rclone serve restic"}},
			},
			wantErr: true,
		},
		{
			name: "background command valid",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "rclone serve restic", ReadyTimeoutSeconds: 15, StopTimeoutSeconds: 5}},
			},
		},
		{
			name: "notification requires explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}},
			},
			wantErr: true,
		},
		{
			name: "notification valid explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}},
			},
		},
		{
			name: "healthchecks allows empty edges bracket mode",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}},
			},
		},
		{
			name: "healthchecks allows explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}},
			},
		},
		{
			name: "healthchecks allows SCOPE_TASK with explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
				Action:   &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}},
			},
		},
		{
			name: "healthchecks rejects SCOPE_TASK in bracket mode",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}},
				Action:   &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}},
			},
			wantErr: true,
		},
		{
			name: "healthchecks rejects mixed bracket and explicit triggers",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{
					{Scope: v1.Hook_SCOPE_FLOW},
					{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}},
				},
				Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle rejects legacy conditions",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_UNKNOWN},
				Action:     &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
			wantErr: true,
		},
		{
			name: "invalid condition enum rejected",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_Condition(999)},
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
			},
			wantErr: true,
		},
		{
			name: "duplicate trigger scope rejected",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{
					{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}},
					{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT}},
				},
				Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
			},
			wantErr: true,
		},
		{
			name: "duplicate trigger edge rejected",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{
					{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER, v1.Hook_EDGE_ENTER}},
				},
				Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
			},
			wantErr: true,
		},
		{
			name: "legacy actionDocker with empty trigger edges rejected",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateHook(tc.hook)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestEffectiveEdges(t *testing.T) {
	hcHook := &v1.Hook{
		Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}},
	}
	got := EffectiveEdges(hcHook, &v1.Hook_ScopeTrigger{Scope: v1.Hook_SCOPE_FLOW})
	if !slices.Equal(got, AllEdges) {
		t.Fatalf("healthchecks default edges = %v, want %v", got, AllEdges)
	}
	// Mutating returned slice must not affect subsequent calls.
	got[0] = v1.Hook_EDGE_UNSPECIFIED
	if again := EffectiveEdges(hcHook, &v1.Hook_ScopeTrigger{Scope: v1.Hook_SCOPE_FLOW}); again[0] != v1.Hook_EDGE_ENTER {
		t.Fatalf("EffectiveEdges aliased package global slice: %v", again)
	}

	// EDGES-mode hooks must NOT expand DefaultEdges when trigger.Edges is empty.
	discordHook := &v1.Hook{
		Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{}},
	}
	if got := EffectiveEdges(discordHook, &v1.Hook_ScopeTrigger{Scope: v1.Hook_SCOPE_TASK}); len(got) != 0 {
		t.Fatalf("discord EffectiveEdges with empty edges = %v, want empty", got)
	}
}

func TestActionJSONNameAndBuiltinDescriptorsMatchProto(t *testing.T) {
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

	validJSONNames := make(map[string]bool)
	fields := hookActionOneof.Fields()
	for i := 0; i < fields.Len(); i++ {
		validJSONNames[fields.Get(i).JSONName()] = true
	}
	for _, d := range BuiltinDescriptors() {
		if !validJSONNames[d.ActionName] {
			t.Errorf("BuiltinDescriptors() entry %q does not match any Hook.action oneof field JSONName", d.ActionName)
		}
	}
}
