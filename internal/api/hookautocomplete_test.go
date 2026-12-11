package api

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestCollectHookFieldValues_MixedHookTypes(t *testing.T) {
	hooks := []*v1.Hook{
		{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}}},
		{Action: &v1.Hook_ActionTelegram{ActionTelegram: &v1.Hook_Telegram{BotToken: "tok1", ChatId: "chat1"}}},
		{Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.example/1"}}},
		{Action: &v1.Hook_ActionTelegram{ActionTelegram: &v1.Hook_Telegram{BotToken: "tok2"}}},
		{}, // hook without an action
	}

	seen := make(map[string]struct{})
	collectHookFieldValues(hooks, "actionTelegram", "botToken", seen)

	if len(seen) != 2 {
		t.Fatalf("expected 2 values, got %d: %v", len(seen), seen)
	}
	for _, want := range []string{"tok1", "tok2"} {
		if _, ok := seen[want]; !ok {
			t.Errorf("missing value %q in %v", want, seen)
		}
	}
}

func TestCollectHookFieldValues_UnknownActionOrField(t *testing.T) {
	hooks := []*v1.Hook{
		{Action: &v1.Hook_ActionTelegram{ActionTelegram: &v1.Hook_Telegram{BotToken: "tok1"}}},
	}
	seen := make(map[string]struct{})
	collectHookFieldValues(hooks, "actionNope", "botToken", seen)
	collectHookFieldValues(hooks, "actionTelegram", "nope", seen)
	if len(seen) != 0 {
		t.Fatalf("expected no values, got %v", seen)
	}
}
