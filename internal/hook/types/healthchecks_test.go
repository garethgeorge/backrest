package types

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
)

func newTestHookVars(event v1.Hook_Condition) tasks.HookVars {
	return tasks.HookVars{
		Task:    "test-backup",
		Event:   event,
		Repo:    &v1.Repo{Id: "test-repo"},
		Plan:    &v1.Plan{Id: "test-plan", Paths: []string{"/data"}},
		CurTime: time.Unix(1700000000, 0).UTC(),
	}
}

func TestHealthchecksHandlerRegistration(t *testing.T) {
	hook := &v1.Hook{
		Action: &v1.Hook_ActionHealthchecks{
			ActionHealthchecks: &v1.Hook_Healthchecks{
				WebhookUrl: "https://hc-ping.com/test-uuid",
			},
		},
	}

	handler, err := DefaultRegistry().GetHandler(hook)
	if err != nil {
		t.Fatalf("failed to get healthchecks handler: %v", err)
	}
	if handler.Name() != "healthchecks" {
		t.Fatalf("expected handler name %q, got %q", "healthchecks", handler.Name())
	}
}

func TestHealthchecksHandlerStatusCodes(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		respBody   string
		wantErr    bool
	}{
		{name: "200 OK", statusCode: http.StatusOK, respBody: "OK"},
		{name: "201 Created", statusCode: http.StatusCreated, respBody: "OK"},
		{name: "204 No Content", statusCode: http.StatusNoContent},
		{name: "400 Bad Request", statusCode: http.StatusBadRequest, respBody: "bad", wantErr: true},
		{name: "500 Internal Server Error", statusCode: http.StatusInternalServerError, respBody: "err", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.statusCode)
				if tc.respBody != "" {
					_, _ = w.Write([]byte(tc.respBody))
				}
			}))
			defer srv.Close()

			h := healthchecksHandler{}
			hook := &v1.Hook{
				Action: &v1.Hook_ActionHealthchecks{
					ActionHealthchecks: &v1.Hook_Healthchecks{
						WebhookUrl: srv.URL + "/my-check?create=1",
					},
				},
			}

			err := h.Execute(context.Background(), EdgeEvent{Vars: newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), Edge: v1.Hook_EDGE_EXIT_SUCCESS, Logger: zap.NewNop()}, hook)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for status %d, got nil", tc.statusCode)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for status %d: %v", tc.statusCode, err)
			}
		})
	}
}

func TestHealthchecksHandlerConditionsAndQueryParams(t *testing.T) {
	tests := []struct {
		name      string
		basePath  string
		event     v1.Hook_Condition
		wantPath  string
		wantQuery string
	}{
		{
			name:      "snapshot start",
			basePath:  "/uuid-123?create=1&rid=run-42",
			event:     v1.Hook_CONDITION_SNAPSHOT_START,
			wantPath:  "/uuid-123/start",
			wantQuery: "create=1&rid=run-42",
		},
		{
			name:      "prune start",
			basePath:  "/uuid-123?rid=run-42",
			event:     v1.Hook_CONDITION_PRUNE_START,
			wantPath:  "/uuid-123/start",
			wantQuery: "rid=run-42",
		},
		{
			name:      "check start",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_CHECK_START,
			wantPath:  "/uuid-123/start",
			wantQuery: "create=1",
		},
		{
			name:      "forget start",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_FORGET_START,
			wantPath:  "/uuid-123/start",
			wantQuery: "create=1",
		},
		{
			name:      "snapshot success",
			basePath:  "/uuid-123?create=1&rid=run-42",
			event:     v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
			wantPath:  "/uuid-123",
			wantQuery: "create=1&rid=run-42",
		},
		{
			name:      "prune success",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_PRUNE_SUCCESS,
			wantPath:  "/uuid-123",
			wantQuery: "create=1",
		},
		{
			name:      "check success",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_CHECK_SUCCESS,
			wantPath:  "/uuid-123",
			wantQuery: "create=1",
		},
		{
			name:      "forget success",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_FORGET_SUCCESS,
			wantPath:  "/uuid-123",
			wantQuery: "create=1",
		},
		{
			name:      "snapshot warning pings base",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_SNAPSHOT_WARNING,
			wantPath:  "/uuid-123",
			wantQuery: "create=1",
		},
		{
			name:      "snapshot skipped pings base",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_SNAPSHOT_SKIPPED,
			wantPath:  "/uuid-123",
			wantQuery: "create=1",
		},
		{
			name:      "snapshot error",
			basePath:  "/uuid-123?create=1&rid=run-42",
			event:     v1.Hook_CONDITION_SNAPSHOT_ERROR,
			wantPath:  "/uuid-123/fail",
			wantQuery: "create=1&rid=run-42",
		},
		{
			name:      "any error",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_ANY_ERROR,
			wantPath:  "/uuid-123/fail",
			wantQuery: "create=1",
		},
		{
			name:      "prune error",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_PRUNE_ERROR,
			wantPath:  "/uuid-123/fail",
			wantQuery: "create=1",
		},
		{
			name:      "check error",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_CHECK_ERROR,
			wantPath:  "/uuid-123/fail",
			wantQuery: "create=1",
		},
		{
			name:      "forget error",
			basePath:  "/uuid-123?create=1",
			event:     v1.Hook_CONDITION_FORGET_ERROR,
			wantPath:  "/uuid-123/fail",
			wantQuery: "create=1",
		},
		{
			name:      "snapshot end maps to log",
			basePath:  "/uuid-123?create=1&rid=run-42",
			event:     v1.Hook_CONDITION_SNAPSHOT_END,
			wantPath:  "/uuid-123/log",
			wantQuery: "create=1&rid=run-42",
		},
		{
			name:      "trailing slash start",
			basePath:  "/uuid-123/?create=1",
			event:     v1.Hook_CONDITION_SNAPSHOT_START,
			wantPath:  "/uuid-123/start",
			wantQuery: "create=1",
		},
		{
			name:      "trailing slash before rid on error",
			basePath:  "/uuid-123/?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_ERROR,
			wantPath:  "/uuid-123/fail",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name:      "trailing slash before rid on end",
			basePath:  "/uuid-123/?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_END,
			wantPath:  "/uuid-123/log",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name:      "trailing slash before rid on success",
			basePath:  "/uuid-123/?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
			wantPath:  "/uuid-123/",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name:      "slug URL with rid on start",
			basePath:  "/project-key/my-backup?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_START,
			wantPath:  "/project-key/my-backup/start",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name:      "slug URL with rid on warning",
			basePath:  "/project-key/my-backup?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_WARNING,
			wantPath:  "/project-key/my-backup",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name:      "existing /start segment preserves append behavior",
			basePath:  "/project-key/start?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_START,
			wantPath:  "/project-key/start/start",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name:      "existing /start segment on success",
			basePath:  "/project-key/start?rid=550e8400-e29b-41d4-a716-446655440000",
			event:     v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
			wantPath:  "/project-key/start",
			wantQuery: "rid=550e8400-e29b-41d4-a716-446655440000",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotQuery, gotContentType, gotBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				gotContentType = r.Header.Get("Content-Type")
				bodyBytes, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request body: %v", err)
				}
				gotBody = string(bodyBytes)
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte("OK"))
			}))
			defer srv.Close()

			h := healthchecksHandler{}
			hook := &v1.Hook{
				Action: &v1.Hook_ActionHealthchecks{
					ActionHealthchecks: &v1.Hook_Healthchecks{
						WebhookUrl: srv.URL + tc.basePath,
						Template:   "event={{ .EventName .Event }}",
					},
				},
			}

			_, edge, _ := spec.ConditionToTrigger(tc.event)
			if err := h.Execute(context.Background(), EdgeEvent{Vars: newTestHookVars(tc.event), Edge: edge, Logger: zap.NewNop()}, hook); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if gotMethod != http.MethodPost {
				t.Errorf("expected POST method, got %q", gotMethod)
			}
			if gotPath != tc.wantPath {
				t.Errorf("expected path %q, got %q", tc.wantPath, gotPath)
			}
			if gotQuery != tc.wantQuery {
				t.Errorf("expected query %q, got %q", tc.wantQuery, gotQuery)
			}
			if gotContentType != "text/plain" {
				t.Errorf("expected Content-Type text/plain, got %q", gotContentType)
			}
			if !strings.HasPrefix(gotBody, "event=") {
				t.Errorf("expected rendered payload body, got %q", gotBody)
			}
		})
	}
}

func TestBuildHealthchecksPingURL(t *testing.T) {
	const rid = "550e8400-e29b-41d4-a716-446655440000"

	tests := []struct {
		name    string
		baseURL string
		edge    v1.Hook_Edge
		want    string
		wantErr bool
	}{
		{
			name:    "standard slug URL without query on enter",
			baseURL: "https://hc-ping.com/project-key/backup-slug",
			edge:    v1.Hook_EDGE_ENTER,
			want:    "https://hc-ping.com/project-key/backup-slug/start",
		},
		{
			name:    "standard slug URL without query on success",
			baseURL: "https://hc-ping.com/project-key/backup-slug",
			edge:    v1.Hook_EDGE_EXIT_SUCCESS,
			want:    "https://hc-ping.com/project-key/backup-slug",
		},
		{
			name:    "rid query parameter preserved on enter",
			baseURL: "https://hc-ping.com/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			want:    "https://hc-ping.com/slug/start?rid=" + rid,
		},
		{
			name:    "rid query parameter preserved on error",
			baseURL: "https://hc-ping.com/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_ERROR,
			want:    "https://hc-ping.com/slug/fail?rid=" + rid,
		},
		{
			name:    "rid query parameter preserved on warning",
			baseURL: "https://hc-ping.com/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_WARNING,
			want:    "https://hc-ping.com/slug?rid=" + rid,
		},
		{
			name:    "rid query parameter preserved on skipped",
			baseURL: "https://hc-ping.com/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_SKIPPED,
			want:    "https://hc-ping.com/slug?rid=" + rid,
		},
		{
			name:    "rid query parameter preserved on exit",
			baseURL: "https://hc-ping.com/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT,
			want:    "https://hc-ping.com/slug/log?rid=" + rid,
		},
		{
			name:    "rid query parameter preserved on success",
			baseURL: "https://hc-ping.com/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_SUCCESS,
			want:    "https://hc-ping.com/slug?rid=" + rid,
		},
		{
			name:    "trailing slash before rid on enter",
			baseURL: "https://hc-ping.com/slug/?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			want:    "https://hc-ping.com/slug/start?rid=" + rid,
		},
		{
			name:    "trailing slash before rid on error",
			baseURL: "https://hc-ping.com/slug/?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_ERROR,
			want:    "https://hc-ping.com/slug/fail?rid=" + rid,
		},
		{
			name:    "trailing slash before rid on unspecified defaults to fail",
			baseURL: "https://hc-ping.com/slug/?rid=" + rid,
			edge:    v1.Hook_EDGE_UNSPECIFIED,
			want:    "https://hc-ping.com/slug/fail?rid=" + rid,
		},
		{
			name:    "trailing slash before rid on exit",
			baseURL: "https://hc-ping.com/slug/?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT,
			want:    "https://hc-ping.com/slug/log?rid=" + rid,
		},
		{
			name:    "trailing slash before rid on success",
			baseURL: "https://hc-ping.com/slug/?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_SUCCESS,
			want:    "https://hc-ping.com/slug/?rid=" + rid,
		},
		{
			name:    "preserves scheme host query and fragment",
			baseURL: "http://hc.internal:8000/ping/uuid?create=1&rid=" + rid + "#anchor",
			edge:    v1.Hook_EDGE_ENTER,
			want:    "http://hc.internal:8000/ping/uuid/start?create=1&rid=" + rid + "#anchor",
		},
		{
			name:    "preserves percent-encoded path segment",
			baseURL: "https://hc-ping.com/team%2Fproj/slug?rid=" + rid,
			edge:    v1.Hook_EDGE_EXIT_ERROR,
			want:    "https://hc-ping.com/team%2Fproj/slug/fail?rid=" + rid,
		},
		{
			name:    "empty path appends leading slash",
			baseURL: "https://hc-ping.com?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			want:    "https://hc-ping.com/start?rid=" + rid,
		},
		{
			name:    "existing /start segment keeps suffix append behavior",
			baseURL: "https://hc-ping.com/slug/start?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			want:    "https://hc-ping.com/slug/start/start?rid=" + rid,
		},
		{
			name:    "malformed missing protocol scheme",
			baseURL: "://bad-url",
			edge:    v1.Hook_EDGE_ENTER,
			wantErr: true,
		},
		{
			name:    "empty url",
			baseURL: "",
			edge:    v1.Hook_EDGE_ENTER,
			wantErr: true,
		},
		{
			name:    "missing scheme",
			baseURL: "hc-ping.com/uuid?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			wantErr: true,
		},
		{
			name:    "relative path only",
			baseURL: "/uuid?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			wantErr: true,
		},
		{
			name:    "opaque host:port without scheme",
			baseURL: "hc-ping.com:8080/uuid?rid=" + rid,
			edge:    v1.Hook_EDGE_ENTER,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildHealthchecksPingURL(tc.baseURL, tc.edge)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.baseURL, got)
				}
				if !strings.Contains(err.Error(), "parsing webhook URL") {
					t.Fatalf("expected parsing webhook URL error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("buildHealthchecksPingURL(%q, %v) = %q, want %q", tc.baseURL, tc.edge, got, tc.want)
			}
		})
	}
}

func TestHealthchecksHandlerInvalidWebhookURL(t *testing.T) {
	for _, rawURL := range []string{"", "://bad-url", "hc-ping.com/uuid"} {
		t.Run(rawURL, func(t *testing.T) {
			h := healthchecksHandler{}
			hook := &v1.Hook{
				Action: &v1.Hook_ActionHealthchecks{
					ActionHealthchecks: &v1.Hook_Healthchecks{
						WebhookUrl: rawURL,
						Template:   "ok",
					},
				},
			}
			err := h.Execute(context.Background(), EdgeEvent{Vars: newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_START), Edge: v1.Hook_EDGE_ENTER, Logger: zap.NewNop()}, hook)
			if err == nil {
				t.Fatalf("expected error for invalid webhook URL %q, got nil", rawURL)
			}
			if !strings.Contains(err.Error(), "parsing webhook URL") {
				t.Fatalf("expected parsing webhook URL error, got %v", err)
			}
		})
	}
}

func TestHealthchecksHandlerTimeout(t *testing.T) {
	t.Run("http client timeout", func(t *testing.T) {
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		h := healthchecksHandler{
			client: &http.Client{Timeout: 50 * time.Millisecond},
		}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionHealthchecks{
				ActionHealthchecks: &v1.Hook_Healthchecks{
					WebhookUrl: srv.URL + "/uuid-123",
				},
			},
		}

		start := time.Now()
		err := h.Execute(context.Background(), EdgeEvent{Vars: newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), Edge: v1.Hook_EDGE_EXIT_SUCCESS, Logger: zap.NewNop()}, hook)
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected timeout error from hanging server, got nil")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected timeout in ~50ms, took %v", elapsed)
		}
		var netErr net.Error
		if !errors.Is(err, context.DeadlineExceeded) && (!errors.As(err, &netErr) || !netErr.Timeout()) {
			t.Fatalf("expected timeout error, got %v", err)
		}
	})

	t.Run("context deadline", func(t *testing.T) {
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		h := healthchecksHandler{}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionHealthchecks{
				ActionHealthchecks: &v1.Hook_Healthchecks{
					WebhookUrl: srv.URL + "/uuid-123",
				},
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		start := time.Now()
		err := h.Execute(ctx, EdgeEvent{Vars: newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), Edge: v1.Hook_EDGE_EXIT_SUCCESS, Logger: zap.NewNop()}, hook)
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected context deadline error from hanging server, got nil")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected cancellation in ~50ms, took %v", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})
}

func TestWebhookHandlersStatusAndContextTimeout(t *testing.T) {
	makeHooks := func(url string) []struct {
		name    string
		handler Handler
		hook    *v1.Hook
	} {
		return []struct {
			name    string
			handler Handler
			hook    *v1.Hook
		}{
			{
				name:    "discord",
				handler: discordHandler{},
				hook: &v1.Hook{
					Action: &v1.Hook_ActionDiscord{
						ActionDiscord: &v1.Hook_Discord{WebhookUrl: url, Template: "hi"},
					},
				},
			},
			{
				name:    "slack",
				handler: slackHandler{},
				hook: &v1.Hook{
					Action: &v1.Hook_ActionSlack{
						ActionSlack: &v1.Hook_Slack{WebhookUrl: url, Template: "hi"},
					},
				},
			},
			{
				name:    "gotify",
				handler: gotifyHandler{},
				hook: &v1.Hook{
					Action: &v1.Hook_ActionGotify{
						ActionGotify: &v1.Hook_Gotify{BaseUrl: url, Token: "tok", Template: "hi"},
					},
				},
			},
		}
	}

	t.Run("accepts 201 and rejects 500", func(t *testing.T) {
		for _, status := range []int{http.StatusCreated, http.StatusInternalServerError} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))

			for _, tc := range makeHooks(srv.URL) {
				err := tc.handler.Execute(context.Background(), EdgeEvent{Vars: newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), Edge: v1.Hook_EDGE_EXIT_SUCCESS, Logger: zap.NewNop()}, tc.hook)
				if status == http.StatusCreated && err != nil {
					t.Errorf("%s: expected 201 to succeed, got %v", tc.name, err)
				}
				if status == http.StatusInternalServerError && err == nil {
					t.Errorf("%s: expected 500 to fail, got nil", tc.name)
				}
			}
			srv.Close()
		}
	})

	t.Run("aborts on context timeout", func(t *testing.T) {
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		for _, tc := range makeHooks(srv.URL) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			err := tc.handler.Execute(ctx, EdgeEvent{Vars: newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), Edge: v1.Hook_EDGE_EXIT_SUCCESS, Logger: zap.NewNop()}, tc.hook)
			cancel()

			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: expected context.DeadlineExceeded, got %v", tc.name, err)
			}
		}
	})
}

func TestHealthchecksHandlerExplicitEdges(t *testing.T) {
	tests := []struct {
		edge     v1.Hook_Edge
		wantPath string
	}{
		{v1.Hook_EDGE_ENTER, "/check/start"},
		{v1.Hook_EDGE_EXIT_SUCCESS, "/check"},
		{v1.Hook_EDGE_EXIT_WARNING, "/check"},
		{v1.Hook_EDGE_EXIT_SKIPPED, "/check"},
		{v1.Hook_EDGE_EXIT, "/check/log"},
		{v1.Hook_EDGE_EXIT_ERROR, "/check/fail"},
	}

	for _, tc := range tests {
		t.Run(tc.edge.String(), func(t *testing.T) {
			var gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			hook := &v1.Hook{
				Action: &v1.Hook_ActionHealthchecks{
					ActionHealthchecks: &v1.Hook_Healthchecks{
						WebhookUrl: srv.URL + "/check",
						Template:   "ok",
					},
				},
			}
			ev := EdgeEvent{
				Scope:  v1.Hook_SCOPE_FLOW,
				Edge:   tc.edge,
				Vars:   tasks.HookVars{Scope: v1.Hook_SCOPE_FLOW, Edge: tc.edge},
				Logger: zap.NewNop(),
			}
			if err := (healthchecksHandler{}).Execute(context.Background(), ev, hook); err != nil {
				t.Fatalf("Execute(%v) error: %v", tc.edge, err)
			}
			if gotPath != tc.wantPath {
				t.Fatalf("path = %q, want %q", gotPath, tc.wantPath)
			}
		})
	}
}
