package types

import (
	"context"
	"errors"
	"reflect"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

type undeclaredCapabilityHandler struct{}

func (undeclaredCapabilityHandler) Name() string               { return "undeclared" }
func (undeclaredCapabilityHandler) ActionType() reflect.Type { return reflect.TypeOf(&v1.Hook_ActionWebhook{}) }
func (undeclaredCapabilityHandler) RequiredCapability() security.Capability {
	return ""
}
func (undeclaredCapabilityHandler) Execute(_ context.Context, _ *v1.Hook, _ interface{}, _ *zap.Logger, _ v1.Hook_Condition) error {
	return nil
}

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
	slackHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionSlack{ActionSlack: &v1.Hook_Slack{WebhookUrl: "https://example.invalid"}},
	}

	t.Run("hardened disables command and docker hooks while allowing notifications", func(t *testing.T) {
		p, err := security.NewPolicy(security.Config{
			Profile:      "hardened",
			DetectMounts: func() (bool, []security.MountRoot, error) { return false, nil, nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		reg := DefaultRegistry().Clone()
		ApplySecurityPolicy(reg, p)

		for _, deniedHook := range []*v1.Hook{cmdHook, dockerHook} {
			h, err := reg.GetHandler(deniedHook)
			if err != nil {
				t.Fatal(err)
			}
			execErr := h.Execute(context.Background(), deniedHook, nil, zap.NewNop(), v1.Hook_CONDITION_SNAPSHOT_START)
			if !errors.Is(execErr, security.ErrPolicyViolation) {
				t.Fatalf("expected ErrPolicyViolation for %T under hardened, got %v", deniedHook.Action, execErr)
			}
		}

		for _, okHook := range []*v1.Hook{discordHook, slackHook} {
			h, err := reg.GetHandler(okHook)
			if err != nil {
				t.Fatal(err)
			}
			if _, isDisabled := h.(*disabledHookHandler); isDisabled {
				t.Fatalf("expected notification hook %T to remain enabled under hardened", okHook.Action)
			}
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

		for _, h := range []*v1.Hook{cmdHook, dockerHook, discordHook, slackHook} {
			handler, err := reg.GetHandler(h)
			if err != nil {
				t.Fatalf("GetHandler(%T): %v", h.Action, err)
			}
			execErr := handler.Execute(context.Background(), h, nil, zap.NewNop(), v1.Hook_CONDITION_SNAPSHOT_START)
			if !errors.Is(execErr, security.ErrPolicyViolation) {
				t.Fatalf("expected ErrPolicyViolation for %T under strict, got %v", h.Action, execErr)
			}
		}
	})

	t.Run("custom handler with empty capability fails closed when policy is active", func(t *testing.T) {
		p, err := security.NewPolicy(security.Config{
			Profile:      "permissive",
			DetectMounts: func() (bool, []security.MountRoot, error) { return false, nil, nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		reg := DefaultRegistry().Clone()
		reg.RegisterHandler(undeclaredCapabilityHandler{})
		ApplySecurityPolicy(reg, p)

		customHook := &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
			Action:     &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.invalid"}},
		}
		h, err := reg.GetHandler(customHook)
		if err != nil {
			t.Fatal(err)
		}
		execErr := h.Execute(context.Background(), customHook, nil, zap.NewNop(), v1.Hook_CONDITION_SNAPSHOT_START)
		if !errors.Is(execErr, security.ErrPolicyViolation) {
			t.Fatalf("expected fail-closed ErrPolicyViolation for handler without capability, got %v", execErr)
		}
	})
}
