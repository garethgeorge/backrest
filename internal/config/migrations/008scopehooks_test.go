package migrations

import (
	"slices"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"google.golang.org/protobuf/proto"
)

func dockerHook(action v1.Hook_Docker_Action, onErr v1.Hook_OnError, containers []string, timeout int32, onlyRestore bool, conds ...v1.Hook_Condition) *v1.Hook {
	return &v1.Hook{
		Conditions: conds,
		OnError:    onErr,
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:              action,
				Containers:          containers,
				StopTimeoutSeconds:  timeout,
				OnlyRestoreAffected: onlyRestore,
			},
		},
	}
}

func assertValidMigratedHooks(t *testing.T, owner string, hooks []*v1.Hook) {
	t.Helper()
	for _, h := range hooks {
		if h.GetActionDocker() != nil {
			t.Errorf("%s retained legacy action_docker: %+v", owner, h)
		}
		if err := spec.ValidateHook(h); err != nil {
			t.Errorf("%s hook invalid: %v (%+v)", owner, err, h)
		}
	}
}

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
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_UNKNOWN, v1.Hook_CONDITION_SNAPSHOT_END, v1.Hook_CONDITION_PRUNE_ERROR, v1.Hook_CONDITION_CHECK_ERROR},
						Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.example"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR, v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SUCCESS, v1.Hook_CONDITION_SNAPSHOT_ERROR},
						Action:     &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc.example/id"}},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_SUCCESS, v1.Hook_CONDITION_SNAPSHOT_ERROR},
						Action:     &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc.example/backup-only"}},
					},
					dockerHook(v1.Hook_Docker_ACTION_STOP, v1.Hook_ON_ERROR_FATAL, []string{"/db"}, 15, false, v1.Hook_CONDITION_PRUNE_START),
					dockerHook(v1.Hook_Docker_ACTION_START, v1.Hook_ON_ERROR_IGNORE, []string{"db"}, 0, true, v1.Hook_CONDITION_PRUNE_SUCCESS),
					dockerHook(v1.Hook_Docker_ACTION_PAUSE, v1.Hook_ON_ERROR_IGNORE, []string{"orphan"}, 0, false, v1.Hook_CONDITION_PRUNE_START),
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
					dockerHook(v1.Hook_Docker_ACTION_STOP, v1.Hook_ON_ERROR_FATAL, nil, 10, false, v1.Hook_CONDITION_SNAPSHOT_START),
					dockerHook(v1.Hook_Docker_ACTION_START, v1.Hook_ON_ERROR_IGNORE, nil, 0, true, v1.Hook_CONDITION_SNAPSHOT_END),
					dockerHook(v1.Hook_Docker_ACTION_PAUSE, v1.Hook_ON_ERROR_FATAL, nil, 0, false, v1.Hook_CONDITION_SNAPSHOT_START),
					dockerHook(v1.Hook_Docker_ACTION_UNPAUSE, v1.Hook_ON_ERROR_IGNORE, nil, 0, true, v1.Hook_CONDITION_SNAPSHOT_END),
					{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo pre"}}},
					{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END}, Action: &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://webhook.example"}}},
					{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_EXIT_ERROR}}}, Action: &v1.Hook_ActionSlack{ActionSlack: &v1.Hook_Slack{WebhookUrl: "https://slack.example"}}},
				},
			},
			{
				Id:   "p-docker-variants",
				Repo: "r1",
				Hooks: []*v1.Hook{
					dockerHook(v1.Hook_Docker_ACTION_STOP, v1.Hook_ON_ERROR_FATAL, []string{"/pg"}, 0, false, v1.Hook_CONDITION_SNAPSHOT_START),
					dockerHook(v1.Hook_Docker_ACTION_START, v1.Hook_ON_ERROR_IGNORE, []string{"pg"}, 0, true, v1.Hook_CONDITION_SNAPSHOT_END),
					dockerHook(v1.Hook_Docker_ACTION_STOP, v1.Hook_ON_ERROR_CANCEL, nil, 20, false, v1.Hook_CONDITION_SNAPSHOT_START),
					{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo between"}}},
					dockerHook(v1.Hook_Docker_ACTION_START, v1.Hook_ON_ERROR_IGNORE, nil, 0, false, v1.Hook_CONDITION_SNAPSHOT_END),
					dockerHook(v1.Hook_Docker_ACTION_START, v1.Hook_ON_ERROR_IGNORE, []string{"redis", "web"}, 0, true, v1.Hook_CONDITION_SNAPSHOT_END),
					{
						Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
						OnError:  v1.Hook_ON_ERROR_FATAL,
						Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"web", "/redis"}, StopTimeoutSeconds: 5}},
					},
					dockerHook(v1.Hook_Docker_ACTION_STOP, v1.Hook_ON_ERROR_IGNORE, []string{"lone-stop"}, 0, false, v1.Hook_CONDITION_SNAPSHOT_START),
					dockerHook(v1.Hook_Docker_ACTION_PAUSE, v1.Hook_ON_ERROR_IGNORE, []string{"lone-pause"}, 0, false, v1.Hook_CONDITION_SNAPSHOT_START),
					dockerHook(v1.Hook_Docker_ACTION_START, v1.Hook_ON_ERROR_IGNORE, []string{"lone-start"}, 0, false, v1.Hook_CONDITION_SNAPSHOT_END),
					dockerHook(v1.Hook_Docker_ACTION_UNPAUSE, v1.Hook_ON_ERROR_IGNORE, []string{"lone-unpause"}, 0, false, v1.Hook_CONDITION_SNAPSHOT_END),
					dockerHook(v1.Hook_Docker_ACTION_UNKNOWN, v1.Hook_ON_ERROR_IGNORE, nil, 0, false, v1.Hook_CONDITION_SNAPSHOT_START),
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
	if hc := repoHooks[2]; len(hc.Conditions) != 0 || len(hc.Triggers) != 1 || hc.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(hc.Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected single-scope healthchecks hook: %+v", hc)
	}
	if dl := repoHooks[3].GetActionDockerLifecycle(); dl == nil || dl.Mode != v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART ||
		dl.StopTimeoutSeconds != 15 || !dl.OnlyRestoreAffected || !slices.Equal(dl.Containers, []string{"/db"}) ||
		repoHooks[3].OnError != v1.Hook_ON_ERROR_FATAL || repoHooks[3].Triggers[0].Scope != v1.Hook_SCOPE_FLOW {
		t.Fatalf("unexpected repo docker lifecycle hook: %+v", repoHooks[3])
	}

	p1 := cfg.Plans[1].Hooks
	if len(p1) != 5 {
		t.Fatalf("p-presets hooks len = %d, want 5: %+v", len(p1), p1)
	}
	if dl := p1[0].GetActionDockerLifecycle(); dl == nil || dl.Mode != v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART || dl.StopTimeoutSeconds != 10 || !dl.OnlyRestoreAffected || p1[0].OnError != v1.Hook_ON_ERROR_FATAL || p1[0].Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP {
		t.Fatalf("unexpected stop-start preset: %+v", p1[0])
	}
	if dl := p1[1].GetActionDockerLifecycle(); dl == nil || dl.Mode != v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE || !dl.OnlyRestoreAffected || p1[1].OnError != v1.Hook_ON_ERROR_FATAL {
		t.Fatalf("unexpected pause-unpause preset: %+v", p1[1])
	}
	if p1[2].GetActionCommand() == nil || len(p1[2].Conditions) != 0 || len(p1[2].Triggers) != 1 ||
		p1[3].GetActionWebhook() == nil || len(p1[3].Conditions) != 0 || len(p1[3].Triggers) != 1 ||
		p1[4].Triggers[0].Scope != v1.Hook_SCOPE_FLOW {
		t.Fatalf("unexpected p-presets trailing hooks: %+v", p1[2:])
	}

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
		!slices.Equal(dl.Containers, []string{"web", "/redis"}) || p2[3].OnError != v1.Hook_ON_ERROR_FATAL || p2[3].Triggers[0].Scope != v1.Hook_SCOPE_FLOW {
		t.Fatalf("p2[3] unexpected reversed pair: %+v", p2[3])
	}

	for _, r := range cfg.Repos {
		if r != nil {
			assertValidMigratedHooks(t, "repo "+r.Id, r.Hooks)
		}
	}
	for _, p := range cfg.Plans {
		if p != nil {
			assertValidMigratedHooks(t, "plan "+p.Id, p.Hooks)
		}
	}

	snapshot := proto.Clone(cfg).(*v1.Config)
	if err := migration008ScopeHooks(cfg); err != nil {
		t.Fatalf("second migration008ScopeHooks error = %v", err)
	}
	if !proto.Equal(snapshot, cfg) {
		t.Fatalf("migration008ScopeHooks is not idempotent")
	}
}
