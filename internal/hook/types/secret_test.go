package types

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type recordingTaskRunner struct {
	tasks.TaskRunner
	logger *zap.Logger
}

func (r recordingTaskRunner) Logger(ctx context.Context) *zap.Logger {
	return r.logger
}

func TestHookSecretExpansionAndLogRedaction(t *testing.T) {
	dir := t.TempDir()

	writeSecret := func(name, val string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(val+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("discord expands file secret and redacts logs and errors", func(t *testing.T) {
		secretPath := "/webhooks/secret-discord-token"
		var gotPath string
		var fail bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		f := writeSecret("discord_url", srv.URL+secretPath)
		core, logs := observer.New(zap.InfoLevel)
		runner := recordingTaskRunner{logger: zap.New(core)}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionDiscord{
				ActionDiscord: &v1.Hook_Discord{WebhookUrl: "${file:" + f + "}"},
			},
		}

		if err := (discordHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), runner, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err != nil {
			t.Fatalf("discord Execute: %v", err)
		}
		if gotPath != secretPath {
			t.Fatalf("request path = %q, want %q", gotPath, secretPath)
		}
		for _, entry := range logs.All() {
			if strings.Contains(entry.Message, "secret-discord-token") {
				t.Fatalf("log leaked secret URL: %q", entry.Message)
			}
		}

		fail = true
		err := (discordHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), runner, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
		if err == nil || strings.Contains(err.Error(), "secret-discord-token") {
			t.Fatalf("expected non-leaking error, got: %v", err)
		}
	})

	t.Run("slack expands file secret and redacts logs", func(t *testing.T) {
		secretPath := "/services/T00/B00/slack-secret"
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		f := writeSecret("slack_url", srv.URL+secretPath)
		core, logs := observer.New(zap.InfoLevel)
		runner := recordingTaskRunner{logger: zap.New(core)}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionSlack{
				ActionSlack: &v1.Hook_Slack{WebhookUrl: "${file:" + f + "}"},
			},
		}

		if err := (slackHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), runner, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err != nil {
			t.Fatalf("slack Execute: %v", err)
		}
		if gotPath != secretPath {
			t.Fatalf("request path = %q, want %q", gotPath, secretPath)
		}
		for _, entry := range logs.All() {
			if strings.Contains(entry.Message, "slack-secret") {
				t.Fatalf("log leaked secret URL: %q", entry.Message)
			}
		}
	})

	t.Run("gotify expands token and redacts error", func(t *testing.T) {
		var gotToken string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotToken = r.URL.Query().Get("token")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		f := writeSecret("gotify_token", "gotify-secret-tok")
		hook := &v1.Hook{
			Action: &v1.Hook_ActionGotify{
				ActionGotify: &v1.Hook_Gotify{
					BaseUrl: srv.URL,
					Token:   "${file:" + f + "}",
				},
			},
		}
		if err := (gotifyHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err != nil {
			t.Fatalf("gotify Execute: %v", err)
		}
		if gotToken != "gotify-secret-tok" {
			t.Fatalf("got token %q, want gotify-secret-tok", gotToken)
		}
	})

	t.Run("healthchecks expands file secret and redacts logs", func(t *testing.T) {
		secretPath := "/hc-secret-uuid"
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		f := writeSecret("hc_url", srv.URL+secretPath)
		core, logs := observer.New(zap.InfoLevel)
		runner := recordingTaskRunner{logger: zap.New(core)}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionHealthchecks{
				ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "${file:" + f + "}"},
			},
		}

		if err := (healthchecksHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_START), runner, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
			t.Fatalf("healthchecks Execute: %v", err)
		}
		if gotPath != secretPath+"/start" {
			t.Fatalf("request path = %q, want %q", gotPath, secretPath+"/start")
		}
		for _, entry := range logs.All() {
			if strings.Contains(entry.Message, "hc-secret-uuid") {
				t.Fatalf("log leaked secret URL: %q", entry.Message)
			}
		}
	})

	t.Run("shoutrrr expands file secret and redacts logs", func(t *testing.T) {
		secretPath := "/shoutrrr-secret-hook"
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		f := writeSecret("shoutrrr_url", "generic+"+srv.URL+secretPath)
		core, logs := observer.New(zap.InfoLevel)
		runner := recordingTaskRunner{logger: zap.New(core)}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionShoutrrr{
				ActionShoutrrr: &v1.Hook_Shoutrrr{
					ShoutrrrUrl: "${file:" + f + "}",
					Template:    "hello",
				},
			},
		}

		if err := (shoutrrrHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), runner, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err != nil {
			t.Fatalf("shoutrrr Execute: %v", err)
		}
		if gotPath != secretPath {
			t.Fatalf("request path = %q, want %q", gotPath, secretPath)
		}
		for _, entry := range logs.All() {
			if strings.Contains(entry.Message, "shoutrrr-secret-hook") {
				t.Fatalf("log leaked secret URL: %q", entry.Message)
			}
		}
	})

	t.Run("telegram fails cleanly when secret file is missing", func(t *testing.T) {
		hook := &v1.Hook{
			Action: &v1.Hook_ActionTelegram{
				ActionTelegram: &v1.Hook_Telegram{
					BotToken: "${file:" + filepath.Join(dir, "missing-tg-token") + "}",
					ChatId:   "123",
				},
			},
		}
		if err := (telegramHandler{}).Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err == nil {
			t.Fatal("expected error for missing telegram bot token secret file")
		}
	})
}
