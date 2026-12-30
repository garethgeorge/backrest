package config_test

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	_ "github.com/garethgeorge/backrest/internal/hook/types"
)

func TestValidateConfigDelegatesHookValidation(t *testing.T) {
	cfg := &v1.Config{
		Instance: "test",
		Repos: []*v1.Repo{{
			Id:   "repo1",
			Uri:  "file:///tmp/repo",
			Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Hooks: []*v1.Hook{{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: " "}},
			}},
		}},
	}
	if err := config.ValidateConfig(cfg); err == nil {
		t.Fatal("expected ValidateConfig to reject action_background_command with blank command")
	}
}
