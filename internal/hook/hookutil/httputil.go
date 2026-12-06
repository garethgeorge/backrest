package hookutil

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DefaultRequestTimeout bounds outbound hook HTTP requests so slow or hanging
// endpoints do not block the task queue indefinitely.
const DefaultRequestTimeout = 30 * time.Second

const maxResponseBodyBytes = 1 << 20

var defaultClient = &http.Client{
	Timeout: DefaultRequestTimeout,
}

// PostRequest sends an HTTP POST request using the shared timeout-bounded client.
func PostRequest(url string, contentType string, body io.Reader) (string, error) {
	return PostRequestContext(context.Background(), url, contentType, body)
}

// PostRequestContext sends a context-aware HTTP POST request using the shared
// timeout-bounded client.
func PostRequestContext(ctx context.Context, url string, contentType string, body io.Reader) (string, error) {
	return PostRequestWithClient(ctx, defaultClient, url, contentType, body)
}

// PostRequestWithClient sends a context-aware HTTP POST request using client,
// falling back to the shared timeout-bounded client when client is nil.
func PostRequestWithClient(ctx context.Context, client *http.Client, url string, contentType string, body io.Reader) (string, error) {
	if client == nil {
		client = defaultClient
	}
	if ctx == nil {
		ctx = context.Background()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return "", fmt.Errorf("send request %v: %w", url, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	r, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("send request %v: %w", url, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxResponseBodyBytes))
		_ = r.Body.Close()
	}()

	if r.StatusCode < http.StatusOK || r.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("unexpected status %v: %s", r.StatusCode, r.Status)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxResponseBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read response: %w", err)
	}
	return string(bodyBytes), nil
}
