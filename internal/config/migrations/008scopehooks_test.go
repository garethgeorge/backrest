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
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
							v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
							v1.Hook_CONDITION_SNAPSHOT_ERROR,
						},
						Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc.example/backup-only"}},
					},
					// Repo-level paired docker hook with non-lifecycle trigger scope defaults to SCOPE_FLOW.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"/db"}, StopTimeoutSeconds: 15}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_SUCCESS},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, Containers: []string{"db"}, OnlyRestoreAffected: true}},
					},
					// Unpaired repo-level docker hook is dropped.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_START},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE, Containers: []string{"orphan"}}},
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
				Id:   "p-docker-variants",
				Repo: "r1",
				Hooks: []*v1.Hook{
					// Explicit containers with normalization (/pg vs pg).
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"/pg"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, Containers: []string{"pg"}, OnlyRestoreAffected: true}},
					},
					// Non-adjacent pair with OnlyRestoreAffected=false.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_CANCEL,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, StopTimeoutSeconds: 20}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo between"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: false}},
					},
					// Reversed order (START before STOP) with explicit SCOPE_FLOW trigger on START.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_IGNORE,
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, Containers: []string{"redis", "web"}, OnlyRestoreAffected: true}},
					},
					{
						Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
						OnError:  v1.Hook_ON_ERROR_FATAL,
						Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"web", "/redis"}, StopTimeoutSeconds: 5}},
					},
					// Unpaired STOP, PAUSE, START, UNPAUSE, and ACTION_UNKNOWN are all dropped.
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"lone-stop"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE, Containers: []string{"lone-pause"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, Containers: []string{"lone-start"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_UNPAUSE, Containers: []string{"lone-unpause"}}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_UNKNOWN}},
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

	// Repo hooks: discord, multi-scope healthchecks (collapsed to SCOPE_FLOW), single-scope healthchecks (preserved SCOPE_TASK_BACKUP), paired docker lifecycle on SCOPE_FLOW, empty hook.
	repoHooks := cfg.Repos[1].Hooks
	if len(repoHooks) != 5 {
		t.Fatalf("repo hooks len = %d, want 5: %+v", len(repoHooks), repoHooks)
	}
	if len(repoHooks[0].Conditions) != 0 || len(repoHooks[0].Triggers) != 3 {
		t.Fatalf("unexpected discord hook: %+v", repoHooks[0])
	}
	if hc := repoHooks[1]; len(hc.Conditions) != 0 || len(hc.Triggers) != 1 || hc.Triggers[0].Scope != v1.Hook_SCOPE_FLOW || len(hc.Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected multi-scope healthchecks hook: %+v", hc)
	}
	if hcSingle := repoHooks[2]; len(hcSingle.Conditions) != 0 || len(hcSingle.Triggers) != 1 || hcSingle.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(hcSingle.Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected single-scope healthchecks hook: %+v", hcSingle)
	}
	repoDL := repoHooks[3].GetActionDockerLifecycle()
	if repoDL == nil || repoDL.Mode != v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART ||
		repoDL.StopTimeoutSeconds != 15 || !repoDL.OnlyRestoreAffected ||
		!slices.Equal(repoDL.Containers, []string{"/db"}) ||
		repoHooks[3].OnError != v1.Hook_ON_ERROR_FATAL ||
		len(repoHooks[3].Triggers) != 1 || repoHooks[3].Triggers[0].Scope != v1.Hook_SCOPE_FLOW || len(repoHooks[3].Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected repo docker lifecycle hook: %+v", repoHooks[3])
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

	// Non-preset Docker variants: explicit container pair, non-adjacent pair + command, reversed pair; unpaired dropped.
	p2 := cfg.Plans[2].Hooks
	if len(p2) != 4 {
		t.Fatalf("p-docker-variants hooks len = %d, want 4: %+v", len(p2), p2)
	}
	if dl := p2[0].GetActionDockerLifecycle(); dl == nil || !slices.Equal(dl.Containers, []string{"/pg"}) || !dl.OnlyRestoreAffected {
		t.Fatalf("p2[0] unexpected explicit-container pair: %+v", p2[0])
	}
	if dl := p2[1].GetActionDockerLifecycle(); dl == nil || dl.StopTimeoutSeconds != 20 || dl.OnlyRestoreAffected || p2[1].OnError != v1.Hook_ON_ERROR_CANCEL {
		t.Fatalf("p2[1] unexpected non-adjacent pair: %+v", p2[1])
	}
	if p2[2].GetActionCommand() == nil {
		t.Fatalf("p2[2] expected command hook preserved, got %+v", p2[2])
	}
	if dl := p2[3].GetActionDockerLifecycle(); dl == nil || dl.StopTimeoutSeconds != 5 || !dl.OnlyRestoreAffected ||
		!slices.Equal(dl.Containers, []string{"web", "/redis"}) ||
		p2[3].OnError != v1.Hook_ON_ERROR_FATAL ||
		p2[3].Triggers[0].Scope != v1.Hook_SCOPE_FLOW {
		t.Fatalf("p2[3] unexpected reversed pair: %+v", p2[3])
	}

	// Zero action_docker hooks remain and every remaining hook passes spec.ValidateHook.
	for _, r := range cfg.Repos {
		if r == nil {
			continue
		}
		for _, h := range r.Hooks {
			if h.GetActionDocker() != nil {
				t.Errorf("repo %s retained legacy action_docker: %+v", r.Id, h)
			}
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
			if h.GetActionDocker() != nil {
				t.Errorf("plan %s retained legacy action_docker: %+v", p.Id, h)
			}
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
