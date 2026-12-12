package types

import (
	"context"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

func TestApplySecurityPolicy(t *testing.T) {
	cmdHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
	}
	dockerHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
	}
	discordHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://example.invalid"}},
	}
	webhookHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.invalid"}},
	}

	t.Run("hardened disables docker hooks only", func(t *testing.T) {
		p, err := security.NewPolicy(security.Config{
			Profile:      "hardened",
			DetectMounts: func() (bool, []security.MountRoot, error) { return false, nil, nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		reg := DefaultRegistry().Clone()
		ApplySecurityPolicy(reg, p)

		hDocker, err := reg.GetHandler(dockerHook)
		if err != nil {
			t.Fatal(err)
		}
		execErr := hDocker.Execute(context.Background(), dockerHook, nil, zap.NewNop(), v1.Hook_CONDITION_SNAPSHOT_START)
		if execErr == nil || !strings.Contains(execErr.Error(), "docker lifecycle hooks are disabled") {
			t.Fatalf("expected docker disabled error, got %v", execErr)
		}

		hCmd, err := reg.GetHandler(cmdHook)
		if err != nil {
			t.Fatal(err)
		}
		if _, isDisabled := hCmd.(*disabledHookHandler); isDisabled {
			t.Fatal("expected command hook to remain enabled under hardened")
		}

		hDiscord, err := reg.GetHandler(discordHook)
		if err != nil {
			t.Fatal(err)
		}
		if _, isDisabled := hDiscord.(*disabledHookHandler); isDisabled {
			t.Fatal("expected discord hook to remain enabled under hardened")
		}
	})

	t.Run("strict disables command, docker, and notification hooks", func(t *testing.T) {
		p, err := security.NewPolicy(security.Config{
			Profile:      "strict",
			DetectMounts: func() (bool, []security.MountRoot, error) { return false, nil, nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		reg := DefaultRegistry().Clone()
		ApplySecurityPolicy(reg, p)

		for _, h := range []*v1.Hook{cmdHook, dockerHook, discordHook, webhookHook} {
			handler, err := reg.GetHandler(h)
			if err != nil {
				t.Fatalf("GetHandler(%T): %v", h.Action, err)
			}
			if err := handler.Execute(context.Background(), h, nil, zap.NewNop(), v1.Hook_CONDITION_SNAPSHOT_START); err == nil {
				t.Fatalf("expected disabled error for %T under strict", h.Action)
			}
		}
	})
}
