package config_test

import (
	"slices"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	_ "github.com/garethgeorge/backrest/internal/hook/types"
)

func TestValidateConfigDelegatesHookValidation(t *testing.T) {
	validGUID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	makeCfg := func(hooks []*v1.Hook) *v1.Config {
		return &v1.Config{
			Instance: "test",
			Repos: []*v1.Repo{
				{Id: "repo1", Uri: "file:///tmp/repo", Guid: validGUID, Hooks: hooks},
			},
		}
	}

	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
		check   func(t *testing.T, h *v1.Hook)
	}{
		{
			name: "rejects command exit_command with explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "rejects background command missing script",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: " "}},
			},
			wantErr: true,
		},
		{
			name: "rejects action_docker missing action",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{}},
			},
			wantErr: true,
		},
		{
			name: "normalizes action_docker containers",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action: &v1.Hook_ActionDocker{
					ActionDocker: &v1.Hook_Docker{
						Action:     v1.Hook_Docker_ACTION_STOP,
						Containers: []string{"/postgres", "postgres"},
					},
				},
			},
			check: func(t *testing.T, h *v1.Hook) {
				if got := h.GetActionDocker().GetContainers(); !slices.Equal(got, []string{"postgres"}) {
					t.Fatalf("containers = %v, want [postgres]", got)
				}
			},
		},
		{
			name: "rejects action_docker_lifecycle missing mode",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{}},
			},
			wantErr: true,
		},
		{
			name: "normalizes action_docker_lifecycle containers",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action: &v1.Hook_ActionDockerLifecycle{
					ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
						Mode:       v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE,
						Containers: []string{"/redis", "redis"},
					},
				},
			},
			check: func(t *testing.T, h *v1.Hook) {
				if got := h.GetActionDockerLifecycle().GetContainers(); !slices.Equal(got, []string{"redis"}) {
					t.Fatalf("containers = %v, want [redis]", got)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := config.ValidateConfig(makeCfg([]*v1.Hook{tc.hook}))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateConfig() err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.check != nil && err == nil {
				tc.check(t, tc.hook)
			}
		})
	}
}
