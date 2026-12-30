package migrations

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"google.golang.org/protobuf/proto"
)

func TestMigration008ScopeHooks(t *testing.T) {
	cfg := &v1.Config{
		Version:  7,
		Instance: "inst",
		Repos: []*v1.Repo{
			nil,
			{
				Id: "r1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_UNKNOWN,
							v1.Hook_CONDITION_SNAPSHOT_END,
							v1.Hook_CONDITION_PRUNE_ERROR,
							v1.Hook_CONDITION_CHECK_ERROR,
						},
						Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.example"}},
					},
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_ANY_ERROR,
							v1.Hook_CONDITION_SNAPSHOT_START,
							v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
							v1.Hook_CONDITION_SNAPSHOT_ERROR,
						},
						Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc.example/id"}},
					},
					{},
				},
			},
		},
		Plans: []*v1.Plan{
			nil,
			{
				Id:   "p-presets",
				Repo: "r1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, StopTimeoutSeconds: 10}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_UNPAUSE, OnlyRestoreAffected: true}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo pre"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://webhook.example"}},
					},
					{
						Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
						Action:   &v1.Hook_ActionSlack{ActionSlack: &v1.Hook_Slack{WebhookUrl: "https://slack.example"}},
					},
				},
			},
			{
				Id:   "p-non-preset-docker",
				Repo: "r1",
				Hooks: []*v1.Hook{
					// Explicit containers: must NOT collapse.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"pg"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, Containers: []string{"pg"}, OnlyRestoreAffected: true}},
					},
					// Non-adjacent: must NOT collapse.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo between"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
					},
					// Reversed order: must NOT collapse.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
					},
					// Non-default end OnError: must NOT collapse.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
					},
					// OnlyRestoreAffected == false: must NOT collapse.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: false}},
					},
				},
			},
		},
	}

	if err := ApplyMigrations(cfg); err != nil {
		t.Fatalf("ApplyMigrations error = %v", err)
	}
	if cfg.Version != CurrentVersion {
		t.Fatalf("Version = %d, want %d", cfg.Version, CurrentVersion)
	}

	// Repo hooks converted uniformly.
	discord := cfg.Repos[1].Hooks[0]
	if len(discord.Conditions) != 0 || len(discord.Triggers) != 3 {
		t.Fatalf("unexpected discord hook: %+v", discord)
	}
	hc := cfg.Repos[1].Hooks[1]
	if len(hc.Conditions) != 0 || len(hc.Triggers) != 2 {
		t.Fatalf("unexpected healthchecks hook: %+v", hc)
	}

	// Both adjacent DockerPlanControls presets collapsed; other hooks converted uniformly.
	p1 := cfg.Plans[1].Hooks
	if len(p1) != 5 {
		t.Fatalf("p-presets hooks len = %d, want 5: %+v", len(p1), p1)
	}
	stopDL := p1[0].GetActionDockerLifecycle()
	if stopDL == nil || stopDL.Mode != v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART ||
		stopDL.StopTimeoutSeconds != 10 || !stopDL.OnlyRestoreAffected ||
		p1[0].OnError != v1.Hook_ON_ERROR_FATAL ||
		len(p1[0].Triggers) != 1 || p1[0].Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(p1[0].Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected collapsed stop-start preset: %+v", p1[0])
	}
	pauseDL := p1[1].GetActionDockerLifecycle()
	if pauseDL == nil || pauseDL.Mode != v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE ||
		!pauseDL.OnlyRestoreAffected || p1[1].OnError != v1.Hook_ON_ERROR_FATAL {
		t.Fatalf("unexpected collapsed pause-unpause preset: %+v", p1[1])
	}
	if p1[2].GetActionCommand() == nil || len(p1[2].Conditions) != 0 || len(p1[2].Triggers) != 1 {
		t.Fatalf("unexpected command hook: %+v", p1[2])
	}
	if p1[3].GetActionWebhook() == nil || len(p1[3].Conditions) != 0 || len(p1[3].Triggers) != 1 {
		t.Fatalf("unexpected webhook hook: %+v", p1[3])
	}
	if p1[4].Triggers[0].Scope != v1.Hook_SCOPE_FLOW {
		t.Fatalf("expected already-migrated slack trigger preserved, got %+v", p1[4].Triggers)
	}

	// All non-preset Docker hooks remained action_docker with conditions converted to triggers.
	p2 := cfg.Plans[2].Hooks
	if len(p2) != 11 {
		t.Fatalf("p-non-preset-docker hooks len = %d, want 11", len(p2))
	}
	for i, h := range p2 {
		if len(h.Conditions) != 0 || len(h.Triggers) != 1 {
			t.Errorf("p2[%d] conditions not converted uniformly: %+v", i, h)
		}
		if i != 3 && h.GetActionDocker() == nil {
			t.Errorf("p2[%d] expected legacy action_docker preserved, got %+v", i, h)
		}
	}

	// Every migrated hook must pass spec.ValidateHook.
	for _, r := range cfg.Repos {
		if r == nil {
			continue
		}
		for _, h := range r.Hooks {
			if err := spec.ValidateHook(h); err != nil {
				t.Errorf("repo %s hook invalid: %v (%+v)", r.Id, err, h)
			}
		}
	}
	for _, p := range cfg.Plans {
		if p == nil {
			continue
		}
		for _, h := range p.Hooks {
			if err := spec.ValidateHook(h); err != nil {
				t.Errorf("plan %s hook invalid: %v (%+v)", p.Id, err, h)
			}
		}
	}

	// Idempotency.
	snapshot := proto.Clone(cfg).(*v1.Config)
	if err := migration008ScopeHooks(cfg); err != nil {
		t.Fatalf("second migration008ScopeHooks error = %v", err)
	}
	if !proto.Equal(snapshot, cfg) {
		t.Fatalf("migration008ScopeHooks is not idempotent")
	}
}
