package types

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestTelegramHandlerRegistration(t *testing.T) {
	// Test that the telegram handler is registered
	hook := &v1.Hook{
		Action: &v1.Hook_ActionTelegram{
			ActionTelegram: &v1.Hook_Telegram{
				BotToken: "test-token",
				ChatId:   "12345",
				Template: "test template",
			},
		},
	}

	handler, err := DefaultRegistry().GetHandler(hook)
	if err != nil {
		t.Fatalf("Failed to get telegram handler: %v", err)
	}

	if handler.Name() != "telegram" {
		t.Errorf("Expected handler name to be 'telegram', got '%s'", handler.Name())
	}
}

func TestTelegramDisableNotification(t *testing.T) {
	tests := []struct {
		name                string
		disableNotification bool
		wantPresent         bool
	}{
		{name: "default omitted", disableNotification: false, wantPresent: false},
		{name: "silent true", disableNotification: true, wantPresent: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &got)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			origURL := telegramAPIBaseURL
			telegramAPIBaseURL = srv.URL
			t.Cleanup(func() { telegramAPIBaseURL = origURL })

			hook := &v1.Hook{
				Action: &v1.Hook_ActionTelegram{
					ActionTelegram: &v1.Hook_Telegram{
						BotToken:            "test-token",
						ChatId:              "12345",
						Template:            "hello",
						DisableNotification: tc.disableNotification,
					},
				},
			}
			if err := (telegramHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			val, present := got["disable_notification"]
			if present != tc.wantPresent || (tc.wantPresent && val != true) {
				t.Fatalf("disable_notification = (%v, %v), want present=%v", val, present, tc.wantPresent)
			}
		})
	}
}
