package migrations

import (
	"slices"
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
					{
						// Empty hook must be preserved without error.
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "p-paired",
				Repo: "r1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{
							Action:             v1.Hook_Docker_ACTION_STOP,
							Containers:         []string{"/redis", "pg", "pg"},
							StopTimeoutSeconds: 25,
						}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo pre"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{
							Action:              v1.Hook_Docker_ACTION_START,
							Containers:          []string{"pg", "/redis"},
							OnlyRestoreAffected: true,
						}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo post"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://webhook.example"}},
					},
				},
			},
			{
				Id:   "p-pause-and-unmatched",
				Repo: "r1",
				Hooks: []*v1.Hook{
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
						// Mismatched containers must NOT collapse.
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"a"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, Containers: []string{"b"}}},
					},
					{
						// Already-migrated trigger must remain untouched.
						Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}},
						Action:   &v1.Hook_ActionSlack{ActionSlack: &v1.Hook_Slack{WebhookUrl: "https://slack.example"}},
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

	// Verify repo hooks converted losslessly.
	discord := cfg.Repos[0].Hooks[0]
	if len(discord.Conditions) != 0 || len(discord.Triggers) != 3 {
		t.Fatalf("unexpected discord hook: %+v", discord)
	}
	hc := cfg.Repos[0].Hooks[1]
	if len(hc.Conditions) != 0 || len(hc.Triggers) != 2 {
		t.Fatalf("unexpected healthchecks hook: %+v", hc)
	}

	// Verify Docker STOP+START collapsed at index 0 with mismatched OnError tolerated.
	p1Hooks := cfg.Plans[0].Hooks
	if len(p1Hooks) != 4 {
		t.Fatalf("p-paired hooks len = %d, want 4: %+v", len(p1Hooks), p1Hooks)
	}
	dl := p1Hooks[0].GetActionDockerLifecycle()
	if dl == nil {
		t.Fatalf("expected action_docker_lifecycle at p-paired[0], got %+v", p1Hooks[0])
	}
	if dl.Mode != v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART ||
		!slices.Equal(dl.Containers, []string{"redis", "pg"}) ||
		dl.StopTimeoutSeconds != 25 ||
		!dl.OnlyRestoreAffected ||
		p1Hooks[0].OnError != v1.Hook_ON_ERROR_FATAL {
		t.Fatalf("unexpected collapsed docker lifecycle hook: %+v (onError=%v)", dl, p1Hooks[0].OnError)
	}
	if len(p1Hooks[0].Triggers) != 1 || p1Hooks[0].Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(p1Hooks[0].Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected docker lifecycle triggers: %+v", p1Hooks[0].Triggers)
	}
	// Command hooks were NOT auto-merged.
	if p1Hooks[1].GetActionCommand() == nil || p1Hooks[2].GetActionCommand() == nil {
		t.Fatalf("command hooks must remain separate: %+v", p1Hooks)
	}
	// Webhook migrated losslessly.
	if p1Hooks[3].GetActionWebhook() == nil || len(p1Hooks[3].Conditions) != 0 || len(p1Hooks[3].Triggers) != 1 {
		t.Fatalf("unexpected webhook hook: %+v", p1Hooks[3])
	}

	// Verify PAUSE+UNPAUSE collapsed, mismatched STOP+START stayed legacy action_docker,
	// and already-migrated Slack stayed on SCOPE_FLOW.
	p2Hooks := cfg.Plans[1].Hooks
	if len(p2Hooks) != 4 {
		t.Fatalf("p-pause-and-unmatched hooks len = %d, want 4", len(p2Hooks))
	}
	if p2Hooks[0].GetActionDockerLifecycle().GetMode() != v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE {
		t.Fatalf("expected PAUSE_AND_UNPAUSE at p2[0], got %+v", p2Hooks[0])
	}
	if p2Hooks[1].GetActionDocker() == nil || p2Hooks[2].GetActionDocker() == nil {
		t.Fatalf("expected mismatched docker hooks to remain legacy action_docker: %+v %+v", p2Hooks[1], p2Hooks[2])
	}
	if p2Hooks[3].Triggers[0].Scope != v1.Hook_SCOPE_FLOW {
		t.Fatalf("expected already-migrated slack trigger preserved, got %+v", p2Hooks[3].Triggers)
	}

	// Every migrated hook must pass spec.ValidateHook.
	for _, r := range cfg.Repos {
		for _, h := range r.Hooks {
			if err := spec.ValidateHook(h); err != nil {
				t.Errorf("repo %s hook invalid: %v (%+v)", r.Id, err, h)
			}
		}
	}
	for _, p := range cfg.Plans {
		for _, h := range p.Hooks {
			if err := spec.ValidateHook(h); err != nil {
				t.Errorf("plan %s hook invalid: %v (%+v)", p.Id, err, h)
			}
		}
	}

	// Idempotency: re-running migration008ScopeHooks produces an identical config.
	snapshot := proto.Clone(cfg).(*v1.Config)
	if err := migration008ScopeHooks(cfg); err != nil {
		t.Fatalf("second migration008ScopeHooks error = %v", err)
	}
	if !proto.Equal(snapshot, cfg) {
		t.Fatalf("migration008ScopeHooks is not idempotent")
	}
}

func TestMigration008ScopeHooksEdgeCases(t *testing.T) {
	cfg := &v1.Config{
		Version:  7,
		Instance: "inst",
		Repos:    []*v1.Repo{nil},
		Plans: []*v1.Plan{
			nil,
			{
				Id:   "reverse-order",
				Repo: "r1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, StopTimeoutSeconds: 12}},
					},
				},
			},
			{
				Id:   "conflicting-on-error",
				Repo: "r1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START}},
					},
				},
			},
			{
				Id:   "blank-container-no-collapse",
				Repo: "r1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"   "}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START}},
					},
				},
			},
		},
	}

	if err := ApplyMigrations(cfg); err != nil {
		t.Fatalf("ApplyMigrations error = %v", err)
	}

	rev := cfg.Plans[1].Hooks
	if len(rev) != 1 || rev[0].GetActionDockerLifecycle().GetMode() != v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART || rev[0].GetActionDockerLifecycle().GetStopTimeoutSeconds() != 12 {
		t.Fatalf("expected reverse-ordered pair to collapse, got %+v", rev)
	}
	conflict := cfg.Plans[2].Hooks
	if len(conflict) != 2 || conflict[0].GetActionDocker() == nil || conflict[1].GetActionDocker() == nil {
		t.Fatalf("expected conflicting non-default end OnError not to collapse, got %+v", conflict)
	}
	blank := cfg.Plans[3].Hooks
	if len(blank) != 2 || blank[0].GetActionDocker() == nil || blank[1].GetActionDocker() == nil {
		t.Fatalf("expected blank container entry not to collapse with empty list, got %+v", blank)
	}
}
