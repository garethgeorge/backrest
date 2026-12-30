package config

import (
	"math"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
)

func TestCleanupOrphanedRemoteReposAndPlans(t *testing.T) {
	tests := []struct {
		name          string
		config        *v1.Config
		wantRepoIDs   []string
		wantPlanIDs   []string
	}{
		{
			name: "no remote repos, nothing removed",
			config: &v1.Config{
				Repos: []*v1.Repo{
					{Id: "local-repo", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				},
				Plans: []*v1.Plan{
					{Id: "plan1", Repo: "local-repo", Paths: []string{"/data"}},
				},
			},
			wantRepoIDs: []string{"local-repo"},
			wantPlanIDs: []string{"plan1"},
		},
		{
			name: "remote repo with valid peer is kept",
			config: &v1.Config{
				Repos: []*v1.Repo{
					{Id: "local-repo", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					{Id: "remote-repo", Uri: "file:///tmp/remote", Guid: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", OriginInstanceId: "server-a"},
				},
				Plans: []*v1.Plan{
					{Id: "plan1", Repo: "local-repo", Paths: []string{"/data"}},
					{Id: "plan2", Repo: "remote-repo", Paths: []string{"/data"}},
				},
				Multihost: &v1.Multihost{
					KnownHosts: []*v1.Multihost_Peer{
						{InstanceId: "server-a", Keyid: "key-a", InstanceUrl: "http://server-a:9898"},
					},
				},
			},
			wantRepoIDs: []string{"local-repo", "remote-repo"},
			wantPlanIDs: []string{"plan1", "plan2"},
		},
		{
			name: "remote repo orphaned when peer removed",
			config: &v1.Config{
				Repos: []*v1.Repo{
					{Id: "local-repo", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					{Id: "remote-repo", Uri: "file:///tmp/remote", Guid: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", OriginInstanceId: "server-a"},
				},
				Plans: []*v1.Plan{
					{Id: "plan1", Repo: "local-repo", Paths: []string{"/data"}},
					{Id: "plan2", Repo: "remote-repo", Paths: []string{"/data"}},
				},
				Multihost: &v1.Multihost{},
			},
			wantRepoIDs: []string{"local-repo"},
			wantPlanIDs: []string{"plan1"},
		},
		{
			name: "authorized client peer keeps remote repo",
			config: &v1.Config{
				Repos: []*v1.Repo{
					{Id: "remote-repo", Uri: "file:///tmp/remote", Guid: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", OriginInstanceId: "client-b"},
				},
				Plans: []*v1.Plan{
					{Id: "plan1", Repo: "remote-repo", Paths: []string{"/data"}},
				},
				Multihost: &v1.Multihost{
					AuthorizedClients: []*v1.Multihost_Peer{
						{InstanceId: "client-b", Keyid: "key-b"},
					},
				},
			},
			wantRepoIDs: []string{"remote-repo"},
			wantPlanIDs: []string{"plan1"},
		},
		{
			name: "multiple orphaned repos and plans cleaned up",
			config: &v1.Config{
				Repos: []*v1.Repo{
					{Id: "local", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					{Id: "remote-a", Uri: "file:///tmp/a", Guid: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", OriginInstanceId: "gone-server"},
					{Id: "remote-b", Uri: "file:///tmp/b", Guid: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", OriginInstanceId: "gone-server"},
				},
				Plans: []*v1.Plan{
					{Id: "local-plan", Repo: "local", Paths: []string{"/data"}},
					{Id: "plan-a", Repo: "remote-a", Paths: []string{"/data"}},
					{Id: "plan-b", Repo: "remote-b", Paths: []string{"/data"}},
				},
				Multihost: &v1.Multihost{},
			},
			wantRepoIDs: []string{"local"},
			wantPlanIDs: []string{"local-plan"},
		},
		{
			name: "plan referencing local repo not removed even if remote repos cleaned",
			config: &v1.Config{
				Repos: []*v1.Repo{
					{Id: "local", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					{Id: "remote", Uri: "file:///tmp/remote", Guid: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", OriginInstanceId: "gone"},
				},
				Plans: []*v1.Plan{
					{Id: "kept-plan", Repo: "local", Paths: []string{"/data"}},
					{Id: "removed-plan", Repo: "remote", Paths: []string{"/data"}},
				},
				Multihost: &v1.Multihost{},
			},
			wantRepoIDs: []string{"local"},
			wantPlanIDs: []string{"kept-plan"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cleanupOrphanedRemoteReposAndPlans(tc.config)

			gotRepoIDs := make([]string, len(tc.config.Repos))
			for i, r := range tc.config.Repos {
				gotRepoIDs[i] = r.Id
			}

			gotPlanIDs := make([]string, len(tc.config.Plans))
			for i, p := range tc.config.Plans {
				gotPlanIDs[i] = p.Id
			}

			if !sliceEqual(gotRepoIDs, tc.wantRepoIDs) {
				t.Errorf("repos = %v, want %v", gotRepoIDs, tc.wantRepoIDs)
			}
			if !sliceEqual(gotPlanIDs, tc.wantPlanIDs) {
				t.Errorf("plans = %v, want %v", gotPlanIDs, tc.wantPlanIDs)
			}
		})
	}
}

func TestValidateRepoForgetPolicy(t *testing.T) {
	validGUID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	baseConfig := func(repo *v1.Repo) *v1.Config {
		return &v1.Config{Instance: "test", Repos: []*v1.Repo{repo}}
	}

	tests := []struct {
		name    string
		repo    *v1.Repo
		wantErr bool
	}{
		{
			name: "no forget policy is valid",
			repo: &v1.Repo{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID},
		},
		{
			name: "valid forget policy",
			repo: &v1.Repo{
				Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID,
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule:  &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
					Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5}},
				},
			},
		},
		{
			name: "valid forget policy with keep all",
			repo: &v1.Repo{
				Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID,
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule:  &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
					Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true}},
				},
			},
		},
		{
			name: "forget policy with nil retention",
			repo: &v1.Repo{
				Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID,
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
				},
			},
			wantErr: true,
		},
		{
			name: "forget policy with empty retention",
			repo: &v1.Repo{
				Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID,
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule:  &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
					Retention: &v1.RetentionPolicy{},
				},
			},
			wantErr: true,
		},
		{
			name: "forget policy with invalid schedule",
			repo: &v1.Repo{
				Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID,
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule:  &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "bad cron"}},
					Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5}},
				},
			},
			wantErr: true,
		},
		{
			name: "forget policy with empty time bucketed retention",
			repo: &v1.Repo{
				Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID,
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule:  &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
					Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyTimeBucketed{PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{}}},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfig(baseConfig(tc.repo))
			if tc.wantErr && err == nil {
				t.Error("expected error, got nil")
			} else if !tc.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidateMultihostPairingTokens(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatalf("GeneratePrivateKey() error = %v", err)
	}
	cfg := &v1.Config{
		Instance: "test",
		Multihost: &v1.Multihost{
			Identity: id,
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret: "secret",
					Label:  "bad",
					Permissions: []*v1.Multihost_Permission{
						{
							Type:   v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS,
							Scopes: []string{"bad-scope"},
						},
					},
				},
			},
		},
	}
	if err := ValidateConfig(cfg); err == nil {
		t.Fatal("expected ValidateConfig error for invalid pairing token scope")
	}

	cfg.Multihost.PairingTokens[0].Permissions[0].Scopes = []string{"repo:my-repo"}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("unexpected ValidateConfig error for valid pairing token scope: %v", err)
	}
}

func TestValidateMultihostIdentity(t *testing.T) {
	t.Parallel()

	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		cfg     *v1.Config
		wantErr bool
	}{
		{
			name: "seed-only literal ed25519priv passes",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{Ed25519Priv: id.Ed25519Priv},
				},
			},
		},
		{
			name: "secret reference ed25519priv passes offline without file",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{Ed25519Priv: "${file:/nonexistent/identity-seed}"},
				},
			},
		},
		{
			name: "secret reference with matching keyId and ed25519pub passes",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{
						Keyid:       id.Keyid,
						Ed25519Priv: "${ENV_IDENTITY_SEED}",
						Ed25519Pub:  id.Ed25519Pub,
					},
				},
			},
		},
		{
			name: "missing ed25519priv fails even if keyId is set",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{Keyid: id.Keyid},
				},
			},
			wantErr: true,
		},
		{
			name: "unclosed secret reference fails",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{Ed25519Priv: "${file:/unclosed"},
				},
			},
			wantErr: true,
		},
		{
			name: "secret reference with mismatched keyId and ed25519pub fails",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{
						Keyid:       other.Keyid,
						Ed25519Priv: "${file:/nonexistent/seed}",
						Ed25519Pub:  id.Ed25519Pub,
					},
				},
			},
			wantErr: true,
		},
		{
			name: "seed-only catches self-peering via derived keyId",
			cfg: &v1.Config{
				Instance: "test",
				Multihost: &v1.Multihost{
					Identity: &v1.PrivateKey{Ed25519Priv: id.Ed25519Priv},
					AuthorizedClients: []*v1.Multihost_Peer{
						{InstanceId: "peer-1", Keyid: id.Keyid},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfig(tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func sliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestValidateRepoWithoutInlinePassword(t *testing.T) {
	validGUID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tests := []struct {
		name       string
		repo       *v1.Repo
		processEnv map[string]string
		wantErr    bool
	}{
		{
			name: "repo with empty password (process env RESTIC_PASSWORD)",
			repo: &v1.Repo{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID},
			processEnv: map[string]string{
				"RESTIC_PASSWORD": "container-password",
			},
		},
		{
			name: "repo with empty password and no process env still passes structural validation",
			repo: &v1.Repo{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID},
		},
		{
			name: "repo with RESTIC_PASSWORD_FILE in repo env",
			repo: &v1.Repo{
				Id:   "repo1",
				Uri:  "file:///tmp/repo",
				Guid: validGUID,
				Env:  []string{"RESTIC_PASSWORD_FILE=/run/secrets/pw"},
			},
		},
		{
			name: "repo with invalid env entry is rejected",
			repo: &v1.Repo{
				Id:   "repo1",
				Uri:  "file:///tmp/repo",
				Guid: validGUID,
				Env:  []string{"INVALID_NO_EQUALS"},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.processEnv {
				t.Setenv(k, v)
			}
			err := ValidateConfig(&v1.Config{
				Instance: "test",
				Repos:    []*v1.Repo{tc.repo},
			})
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateDockerPlan(t *testing.T) {
	validGUID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	baseRepo := &v1.Repo{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID}

	tests := []struct {
		name    string
		plan    *v1.Plan
		wantErr bool
		check   func(t *testing.T, plan *v1.Plan)
	}{
		{
			name: "multi-container plan with auto_sync_mounts and empty paths",
			plan: &v1.Plan{
				Id:   "docker-hourly",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{
							ContainerName:  "/redis",
							AutoSyncMounts: false,
							MountDestinations: []string{
								"/data",
								"/config",
							},
						},
						{
							ContainerName:  "postgres",
							AutoSyncMounts: true,
						},
					},
				},
			},
			check: func(t *testing.T, plan *v1.Plan) {
				t.Helper()
				got := plan.GetDocker().GetContainers()
				if len(got) != 2 {
					t.Fatalf("got %d containers, want 2", len(got))
				}
				if got[0].ContainerName != "postgres" || got[1].ContainerName != "redis" {
					t.Fatalf("containers not normalized/sorted: %+v", got)
				}
				if !sliceEqual(got[1].MountDestinations, []string{"/config", "/data"}) {
					t.Fatalf("mount destinations not sorted: %v", got[1].MountDestinations)
				}
			},
		},
		{
			name: "docker plan with empty containers slice",
			plan: &v1.Plan{
				Id:     "docker-empty",
				Repo:   "repo1",
				Docker: &v1.DockerPlanConfig{},
			},
			wantErr: true,
		},
		{
			name: "docker plan missing container_name",
			plan: &v1.Plan{
				Id:   "docker-missing-name",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{AutoSyncMounts: true},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "docker plan duplicate container names",
			plan: &v1.Plan{
				Id:   "docker-dup",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "postgres", AutoSyncMounts: true},
						{ContainerName: "/postgres", AutoSyncMounts: true},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "docker plan manual mode without mount destinations",
			plan: &v1.Plan{
				Id:   "docker-no-mounts",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{
							ContainerName:  "nginx",
							AutoSyncMounts: false,
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "docker plan rejects dotdot plan ID",
			plan: &v1.Plan{
				Id:   "..",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "postgres", AutoSyncMounts: true},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "docker plan rejects dotdot container name",
			plan: &v1.Plan{
				Id:   "docker-dotdot",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "..", AutoSyncMounts: true},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "docker plan rejects slash in container name",
			plan: &v1.Plan{
				Id:   "docker-slash",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "stack/postgres", AutoSyncMounts: true},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "docker plan rejects empty mount destination",
			plan: &v1.Plan{
				Id:   "docker-empty-dest",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{
							ContainerName:     "postgres",
							AutoSyncMounts:    false,
							MountDestinations: []string{"/data", "   "},
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "valid action_docker hook normalizes explicit containers",
			plan: &v1.Plan{
				Id:   "docker-hook-ok",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "postgres", AutoSyncMounts: true},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action: &v1.Hook_ActionDocker{
							ActionDocker: &v1.Hook_Docker{
								Action:             v1.Hook_Docker_ACTION_STOP,
								Containers:         []string{"/postgres", "postgres"},
								StopTimeoutSeconds: 15,
							},
						},
					},
				},
			},
			check: func(t *testing.T, plan *v1.Plan) {
				t.Helper()
				got := plan.Hooks[0].GetActionDocker().GetContainers()
				if !sliceEqual(got, []string{"postgres"}) {
					t.Fatalf("expected deduplicated normalized hook containers [postgres], got %v", got)
				}
			},
		},
		{
			name: "action_docker hook with ACTION_UNKNOWN rejected",
			plan: &v1.Plan{
				Id:   "docker-hook-bad-action",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "postgres", AutoSyncMounts: true},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action: &v1.Hook_ActionDocker{
							ActionDocker: &v1.Hook_Docker{
								Action: v1.Hook_Docker_ACTION_UNKNOWN,
							},
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "action_docker hook with negative timeout rejected",
			plan: &v1.Plan{
				Id:   "docker-hook-bad-timeout",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "postgres", AutoSyncMounts: true},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action: &v1.Hook_ActionDocker{
							ActionDocker: &v1.Hook_Docker{
								Action:             v1.Hook_Docker_ACTION_STOP,
								StopTimeoutSeconds: -1,
							},
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "action_docker hook with traversal container rejected",
			plan: &v1.Plan{
				Id:   "docker-hook-bad-container",
				Repo: "repo1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "postgres", AutoSyncMounts: true},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action: &v1.Hook_ActionDocker{
							ActionDocker: &v1.Hook_Docker{
								Action:     v1.Hook_Docker_ACTION_STOP,
								Containers: []string{".."},
							},
						},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &v1.Config{
				Instance: "test",
				Repos:    []*v1.Repo{baseRepo},
				Plans:    []*v1.Plan{tc.plan},
			}
			err := ValidateConfig(cfg)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.check != nil && err == nil {
				tc.check(t, tc.plan)
			}
		})
	}
}

func TestValidateInstanceIDsAndGenericIDs(t *testing.T) {
	t.Parallel()

	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	validGUID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	tests := []struct {
		name    string
		cfg     *v1.Config
		wantErr bool
	}{
		{
			name: "instance ID with spaces is accepted",
			cfg: &v1.Config{
				Instance: "Unraid Backrest Server",
			},
		},
		{
			name: "multihost peer instance IDs with spaces are accepted",
			cfg: &v1.Config{
				Instance: "Primary Backup Server",
				Multihost: &v1.Multihost{
					Identity: id,
					AuthorizedClients: []*v1.Multihost_Peer{
						{InstanceId: "Office Desktop Client", Keyid: clientKey.Keyid},
					},
					KnownHosts: []*v1.Multihost_Peer{
						{InstanceId: "Offsite Storage Host", Keyid: hostKey.Keyid, InstanceUrl: "http://offsite:9898"},
					},
				},
			},
		},
		{
			name: "whitespace-only instance ID is rejected",
			cfg: &v1.Config{
				Instance: "   ",
			},
			wantErr: true,
		},
		{
			name: "instance ID with tab is rejected",
			cfg: &v1.Config{
				Instance: "Server\t1",
			},
			wantErr: true,
		},
		{
			name: "instance ID with comma is rejected",
			cfg: &v1.Config{
				Instance: "Server,1",
			},
			wantErr: true,
		},
		{
			name: "repo ID with spaces is rejected",
			cfg: &v1.Config{
				Instance: "Valid Server",
				Repos: []*v1.Repo{
					{Id: "my repo", Uri: "file:///tmp/repo", Guid: validGUID},
				},
			},
			wantErr: true,
		},
		{
			name: "plan ID with spaces is rejected",
			cfg: &v1.Config{
				Instance: "Valid Server",
				Repos: []*v1.Repo{
					{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID},
				},
				Plans: []*v1.Plan{
					{Id: "my plan", Repo: "repo1", Paths: []string{"/data"}},
				},
			},
			wantErr: true,
		},
		{
			name: "auth user name with spaces is rejected",
			cfg: &v1.Config{
				Instance: "Valid Server",
				Auth: &v1.Auth{
					Users: []*v1.User{
						{Name: "admin user", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "$2a$10$hash"}},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfig(tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateDescriptionLength(t *testing.T) {
	validGUID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tests := []struct {
		name        string
		description string
		wantErr     bool
	}{
		{
			name:        "empty description",
			description: "",
		},
		{
			name:        "multiline unicode description",
			description: "Daily backup of 📸 photos\nIncludes family archives — café & résumé",
		},
		{
			name:        "exact max length in unicode runes",
			description: strings.Repeat("é", MaxDescriptionLength),
		},
		{
			name:        "exceeds max length by one rune",
			description: strings.Repeat("é", MaxDescriptionLength+1),
			wantErr:     true,
		},
	}

	for _, tc := range tests {
		t.Run("repo/"+tc.name, func(t *testing.T) {
			cfg := &v1.Config{
				Instance: "test",
				Repos: []*v1.Repo{
					{
						Id:          "repo1",
						Uri:         "file:///tmp/repo",
						Guid:        validGUID,
						Description: tc.description,
					},
				},
			}
			err := ValidateConfig(cfg)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
		})

		t.Run("plan/"+tc.name, func(t *testing.T) {
			cfg := &v1.Config{
				Instance: "test",
				Repos: []*v1.Repo{
					{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID},
				},
				Plans: []*v1.Plan{
					{
						Id:          "plan1",
						Repo:        "repo1",
						Paths:       []string{"/data"},
						Description: tc.description,
					},
				},
			}
			err := ValidateConfig(cfg)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateConfigAuthEnvHooksAndPercents(t *testing.T) {
	const guid = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	repoCfg := func(mut func(*v1.Repo)) *v1.Config {
		r := &v1.Repo{Id: "repo1", Uri: "file:///tmp/repo", Guid: guid}
		mut(r)
		return &v1.Config{Instance: "test", Repos: []*v1.Repo{r}}
	}
	invalid := []*v1.Config{
		{Instance: "test", Auth: &v1.Auth{Users: []*v1.User{
			{Name: "admin", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "$2a$10$h1"}},
			{Name: "admin", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "$2a$10$h2"}},
		}}},
		repoCfg(func(r *v1.Repo) { r.Env = []string{"=value"} }),
		repoCfg(func(r *v1.Repo) { r.Env = []string{"  =value"} }),
		repoCfg(func(r *v1.Repo) { r.Hooks = []*v1.Hook{{Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: 99}}}} }),
	}
	for _, cfg := range invalid {
		if ValidateConfig(cfg) == nil {
			t.Errorf("expected error for %v", cfg)
		}
	}
	if err := ValidateConfig(repoCfg(func(r *v1.Repo) {
		r.PrunePolicy = &v1.PrunePolicy{MaxUnusedPercent: 100}
		r.CheckPolicy = &v1.CheckPolicy{Mode: &v1.CheckPolicy_ReadDataSubsetPercent{ReadDataSubsetPercent: 0}}
	})); err != nil {
		t.Errorf("valid percent bounds rejected: %v", err)
	}
	for _, bad := range []float64{-1, 100.1, math.NaN()} {
		p := repoCfg(func(r *v1.Repo) { r.PrunePolicy = &v1.PrunePolicy{MaxUnusedPercent: bad} })
		c := repoCfg(func(r *v1.Repo) { r.CheckPolicy = &v1.CheckPolicy{Mode: &v1.CheckPolicy_ReadDataSubsetPercent{ReadDataSubsetPercent: bad}} })
		if ValidateConfig(p) == nil || ValidateConfig(c) == nil {
			t.Errorf("expected error for percentage=%v", bad)
		}
	}
}
