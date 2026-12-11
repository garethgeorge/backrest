package types

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func shoutrrrGenericURL(srvURL string) string {
	return "generic+" + srvURL + "/hook"
}

func TestShoutrrrHandlerRegistration(t *testing.T) {
	hook := &v1.Hook{
		Action: &v1.Hook_ActionShoutrrr{
			ActionShoutrrr: &v1.Hook_Shoutrrr{
				ShoutrrrUrl: "generic+http://example.com/hook",
			},
		},
	}

	handler, err := DefaultRegistry().GetHandler(hook)
	if err != nil {
		t.Fatalf("failed to get shoutrrr handler: %v", err)
	}
	if handler.Name() != "shoutrrr" {
		t.Fatalf("expected handler name %q, got %q", "shoutrrr", handler.Name())
	}
}

func TestShoutrrrHandlerStatusCodes(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		respBody   string
		wantErr    bool
	}{
		{name: "200 OK", statusCode: http.StatusOK, respBody: "ok"},
		{name: "201 Created", statusCode: http.StatusCreated, respBody: "created"},
		{name: "204 No Content", statusCode: http.StatusNoContent},
		{name: "400 Bad Request", statusCode: http.StatusBadRequest, respBody: "bad", wantErr: true},
		{name: "500 Internal Server Error", statusCode: http.StatusInternalServerError, respBody: "err", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				reqBytes, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request body: %v", err)
				}
				gotBody = string(reqBytes)

				w.WriteHeader(tc.statusCode)
				if tc.respBody != "" {
					_, _ = w.Write([]byte(tc.respBody))
				}
			}))
			defer srv.Close()

			h := shoutrrrHandler{}
			hook := &v1.Hook{
				Action: &v1.Hook_ActionShoutrrr{
					ActionShoutrrr: &v1.Hook_Shoutrrr{
						ShoutrrrUrl: shoutrrrGenericURL(srv.URL),
						Template:    "shoutrrr test payload",
					},
				},
			}

			err := h.Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for status %d, got nil", tc.statusCode)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for status %d: %v", tc.statusCode, err)
			}

			if gotMethod != http.MethodPost {
				t.Errorf("expected POST method, got %q", gotMethod)
			}
			if gotPath != "/hook" {
				t.Errorf("expected path /hook, got %q", gotPath)
			}
			if !strings.Contains(gotBody, "shoutrrr test payload") {
				t.Errorf("expected payload in request body, got %q", gotBody)
			}
		})
	}
}

func TestShoutrrrHandlerTimeout(t *testing.T) {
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

		h := shoutrrrHandler{
			client: &http.Client{Timeout: 50 * time.Millisecond},
		}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionShoutrrr{
				ActionShoutrrr: &v1.Hook_Shoutrrr{
					ShoutrrrUrl: shoutrrrGenericURL(srv.URL),
					Template:    "ping",
				},
			},
		}

		start := time.Now()
		err := h.Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected timeout error from hanging server, got nil")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected timeout in ~50ms, took %v", elapsed)
		}
	})

	t.Run("handler timeout option", func(t *testing.T) {
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		h := shoutrrrHandler{
			timeout: 50 * time.Millisecond,
		}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionShoutrrr{
				ActionShoutrrr: &v1.Hook_Shoutrrr{
					ShoutrrrUrl: shoutrrrGenericURL(srv.URL),
					Template:    "ping",
				},
			},
		}

		start := time.Now()
		err := h.Execute(context.Background(), hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected timeout error from hanging server, got nil")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected timeout in ~50ms, took %v", elapsed)
		}
	})
}

func TestShoutrrrHandlerContextCancellation(t *testing.T) {
	t.Run("context deadline exceeded", func(t *testing.T) {
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		h := shoutrrrHandler{}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionShoutrrr{
				ActionShoutrrr: &v1.Hook_Shoutrrr{
					ShoutrrrUrl: shoutrrrGenericURL(srv.URL),
					Template:    "ping",
				},
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		start := time.Now()
		err := h.Execute(ctx, hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
		elapsed := time.Since(start)

		if err == nil {
			t.Fatal("expected deadline error from hanging server, got nil")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected cancellation in ~50ms, took %v", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("explicit context cancel", func(t *testing.T) {
		started := make(chan struct{})
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		h := shoutrrrHandler{}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionShoutrrr{
				ActionShoutrrr: &v1.Hook_Shoutrrr{
					ShoutrrrUrl: shoutrrrGenericURL(srv.URL),
					Template:    "ping",
				},
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()

		start := time.Now()
		err := h.Execute(ctx, hook, newTestHookVars(v1.Hook_CONDITION_SNAPSHOT_SUCCESS), fakeTaskRunner{}, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
		elapsed := time.Since(start)

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected cancellation to return promptly, took %v", elapsed)
		}
	})
}
