package hookutil

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultClientTimeout(t *testing.T) {
	if defaultClient == nil {
		t.Fatal("defaultClient must not be nil")
	}
	if defaultClient.Timeout != DefaultRequestTimeout {
		t.Fatalf("expected defaultClient.Timeout=%v, got %v", DefaultRequestTimeout, defaultClient.Timeout)
	}
	if defaultClient.Timeout <= 0 {
		t.Fatalf("expected positive timeout on defaultClient, got %v", defaultClient.Timeout)
	}
}

func TestPostRequestStatusCodes(t *testing.T) {
	tests := []struct {
		name         string
		statusCode   int
		responseBody string
		wantBody     string
		wantErr      bool
		errContains  string
	}{
		{
			name:         "200 OK",
			statusCode:   http.StatusOK,
			responseBody: "ok",
			wantBody:     "ok",
		},
		{
			name:         "201 Created",
			statusCode:   http.StatusCreated,
			responseBody: "OK",
			wantBody:     "OK",
		},
		{
			name:       "201 Created empty body",
			statusCode: http.StatusCreated,
			wantBody:   "",
		},
		{
			name:         "202 Accepted",
			statusCode:   http.StatusAccepted,
			responseBody: "accepted",
			wantBody:     "accepted",
		},
		{
			name:       "204 No Content",
			statusCode: http.StatusNoContent,
			wantBody:   "",
		},
		{
			name:         "299 upper 2xx boundary",
			statusCode:   299,
			responseBody: "edge ok",
			wantBody:     "edge ok",
		},
		{
			name:         "300 Multiple Choices",
			statusCode:   http.StatusMultipleChoices,
			responseBody: "multiple choices",
			wantErr:      true,
			errContains:  "unexpected status 300",
		},
		{
			name:         "302 Found without Location",
			statusCode:   http.StatusFound,
			responseBody: "found without location",
			wantErr:      true,
			errContains:  "unexpected status 302",
		},
		{
			name:         "400 Bad Request",
			statusCode:   http.StatusBadRequest,
			responseBody: "bad request",
			wantErr:      true,
			errContains:  "unexpected status 400",
		},
		{
			name:         "404 Not Found",
			statusCode:   http.StatusNotFound,
			responseBody: "not found",
			wantErr:      true,
			errContains:  "unexpected status 404",
		},
		{
			name:         "500 Internal Server Error",
			statusCode:   http.StatusInternalServerError,
			responseBody: "server error",
			wantErr:      true,
			errContains:  "unexpected status 500",
		},
		{
			name:         "503 Service Unavailable",
			statusCode:   http.StatusServiceUnavailable,
			responseBody: "unavailable",
			wantErr:      true,
			errContains:  "unexpected status 503",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotContentType, gotReqBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotContentType = r.Header.Get("Content-Type")
				reqBytes, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request body: %v", err)
				}
				gotReqBody = string(reqBytes)

				w.WriteHeader(tc.statusCode)
				if tc.responseBody != "" {
					_, _ = w.Write([]byte(tc.responseBody))
				}
			}))
			defer srv.Close()

			body, err := PostRequest(srv.URL, "text/plain", strings.NewReader("hello payload"))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for status %d, got nil (body=%q)", tc.statusCode, body)
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("expected error containing %q, got %v", tc.errContains, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error for status %d: %v", tc.statusCode, err)
				}
				if body != tc.wantBody {
					t.Fatalf("expected body %q, got %q", tc.wantBody, body)
				}
			}

			if gotMethod != http.MethodPost {
				t.Errorf("expected POST method, got %q", gotMethod)
			}
			if gotContentType != "text/plain" {
				t.Errorf("expected Content-Type text/plain, got %q", gotContentType)
			}
			if gotReqBody != "hello payload" {
				t.Errorf("expected request body %q, got %q", "hello payload", gotReqBody)
			}
		})
	}
}

type trackingReadCloser struct {
	rc      io.ReadCloser
	mu      sync.Mutex
	readEOF bool
	closed  bool
}

func (t *trackingReadCloser) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if errors.Is(err, io.EOF) {
		t.mu.Lock()
		t.readEOF = true
		t.mu.Unlock()
	}
	return n, err
}

func (t *trackingReadCloser) Close() error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	return t.rc.Close()
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestPostRequestDrainsAndClosesBody(t *testing.T) {
	statuses := []int{
		http.StatusOK,
		http.StatusCreated,
		http.StatusNoContent,
		http.StatusBadRequest,
		http.StatusInternalServerError,
	}

	for _, status := range statuses {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				if status != http.StatusNoContent {
					_, _ = w.Write([]byte("response payload"))
				}
			}))
			defer srv.Close()

			var tracker *trackingReadCloser
			baseTransport := srv.Client().Transport
			if baseTransport == nil {
				baseTransport = http.DefaultTransport
			}
			client := &http.Client{
				Timeout: 5 * time.Second,
				Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					resp, err := baseTransport.RoundTrip(req)
					if err != nil {
						return nil, err
					}
					tracker = &trackingReadCloser{rc: resp.Body}
					resp.Body = tracker
					return resp, nil
				}),
			}

			_, err := PostRequestWithClient(context.Background(), client, srv.URL, "text/plain", strings.NewReader("payload"))
			if status >= 200 && status < 300 && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if status >= 400 && err == nil {
				t.Fatalf("expected error for status %d, got nil", status)
			}

			if tracker == nil {
				t.Fatal("expected response body tracker to be recorded")
			}
			tracker.mu.Lock()
			defer tracker.mu.Unlock()
			if !tracker.closed {
				t.Errorf("expected response body to be closed for status %d", status)
			}
			if !tracker.readEOF {
				t.Errorf("expected response body to be drained to EOF for status %d", status)
			}
		})
	}
}

func TestPostRequestWithClientTimeout(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer srv.Close()
	defer close(unblock)

	client := &http.Client{Timeout: 50 * time.Millisecond}
	start := time.Now()
	_, err := PostRequestWithClient(context.Background(), client, srv.URL, "text/plain", strings.NewReader("ping"))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected timeout error from hanging server, got nil")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected request to time out quickly, took %v", elapsed)
	}

	var netErr net.Error
	if !errors.Is(err, context.DeadlineExceeded) && (!errors.As(err, &netErr) || !netErr.Timeout()) {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestPostRequestContextCancellation(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer srv.Close()
	defer close(unblock)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := PostRequestContext(ctx, srv.URL, "text/plain", strings.NewReader("ping"))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected context deadline error from hanging server, got nil")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected context-cancelled request to abort quickly, took %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestPostRequestWithNilClientUsesDefaultClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	}))
	defer srv.Close()

	body, err := PostRequestWithClient(context.Background(), nil, srv.URL, "application/json", strings.NewReader(`{"ok":true}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if body != "created" {
		t.Fatalf("expected body %q, got %q", "created", body)
	}
}

func TestPostRequestCapsLarge2xxResponseBody(t *testing.T) {
	oversized := strings.Repeat("x", maxResponseBodyBytes+4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(oversized))
	}))
	defer srv.Close()

	body, err := PostRequestContext(context.Background(), srv.URL, "text/plain", strings.NewReader("req"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(body) != maxResponseBodyBytes {
		t.Fatalf("expected response body capped at %d bytes, got %d", maxResponseBodyBytes, len(body))
	}
}
