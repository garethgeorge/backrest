package types

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/nicholas-fedor/shoutrrr"
	shoutrrrtypes "github.com/nicholas-fedor/shoutrrr/pkg/types"
	"go.uber.org/zap"
)

type shoutrrrHandler struct {
	client  *http.Client
	timeout time.Duration
}

func (shoutrrrHandler) Name() string {
	return "shoutrrr"
}

func (s shoutrrrHandler) Execute(ctx context.Context, h *v1.Hook, vars interface{}, runner tasks.TaskRunner, event v1.Hook_Condition) error {
	if ctx == nil {
		ctx = context.Background()
	}

	payload, err := hookutil.RenderTemplateOrDefault(h.GetActionShoutrrr().GetTemplate(), hookutil.DefaultTemplate, vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	l := runner.Logger(ctx)
	rawURL := h.GetActionShoutrrr().GetShoutrrrUrl()
	expandedURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding shoutrrr URL: %w", err)
	}
	redactedURL, secretsToScrub := redactShoutrrrURL(rawURL, expandedURL)
	sanitize := func(err error) error {
		err = secret.SanitizeError(err, expandedURL, redactedURL)
		for _, s := range secretsToScrub {
			err = secret.SanitizeError(err, s, "[REDACTED]")
		}
		return err
	}

	l.Sugar().Infof("Sending shoutrrr message to %s", redactedURL)
	l.Debug("Sending shoutrrr message", zap.String("payload", payload))

	timeout := s.timeout
	if timeout <= 0 {
		timeout = hookutil.DefaultRequestTimeout
	}

	sender, err := shoutrrr.CreateSenderWithOptions(shoutrrrtypes.SenderOptions{
		HTTPClient: clientWithContext(ctx, s.client, timeout),
		Timeout:    timeout,
	}, expandedURL)
	if err != nil {
		return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, sanitize(err))
	}

	errCh := sender.SendAsync(payload, nil)
	var errs []error
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, ctx.Err())
		case err, ok := <-errCh:
			if !ok {
				if err := errors.Join(errs...); err != nil {
					if ctx.Err() != nil {
						return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, ctx.Err())
					}
					return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, sanitize(err))
				}
				return nil
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
}

func isSensitiveQueryKey(k string) bool {
	lk := strings.ToLower(k)
	for _, needle := range []string{"password", "pass", "token", "secret", "apikey", "api_key", "auth", "key"} {
		if strings.Contains(lk, needle) {
			return true
		}
	}
	return false
}

func redactShoutrrrURL(rawTemplate, expanded string) (string, []string) {
	base := secret.RedactForLog(rawTemplate, expanded)
	if base != expanded {
		return base, nil
	}
	schemeSep := strings.Index(expanded, "://")
	if schemeSep <= 0 {
		return base, nil
	}
	prefix := expanded[:schemeSep]
	// Handle shoutrrr composite schemes such as generic+http://...
	parseTarget := expanded
	restorePrefix := ""
	if plusIdx := strings.LastIndex(prefix, "+"); plusIdx != -1 {
		restorePrefix = prefix[:plusIdx+1]
		parseTarget = expanded[plusIdx+1:]
	}
	u, err := url.Parse(parseTarget)
	if err != nil {
		return base, nil
	}
	var scrub []string
	changed := false
	if u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			scrub = append(scrub, pw)
			changed = true
		}
	}
	if u.RawQuery != "" {
		q := u.Query()
		qChanged := false
		for k, vals := range q {
			if !isSensitiveQueryKey(k) {
				continue
			}
			for i, v := range vals {
				if v != "" {
					scrub = append(scrub, v)
					vals[i] = "REDACTED"
					qChanged = true
				}
			}
			if qChanged {
				q[k] = vals
			}
		}
		if qChanged {
			u.RawQuery = q.Encode()
			changed = true
		}
	}
	if !changed {
		return base, nil
	}
	redacted := restorePrefix + u.Redacted()
	return redacted, scrub
}

func clientWithContext(ctx context.Context, client *http.Client, timeout time.Duration) *http.Client {
	var cloned http.Client
	if client != nil {
		cloned = *client
	} else {
		cloned = http.Client{Timeout: timeout}
	}
	if cloned.Timeout <= 0 {
		cloned.Timeout = timeout
	}
	baseTransport := cloned.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	cloned.Transport = &contextRoundTripper{
		ctx:  ctx,
		base: baseTransport,
	}
	return &cloned
}

type contextRoundTripper struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t *contextRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.ctx == nil || t.ctx.Done() == nil {
		return t.base.RoundTrip(req)
	}
	if req.Context().Done() == nil {
		return t.base.RoundTrip(req.WithContext(t.ctx))
	}

	reqCtx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(t.ctx, cancel)
	resp, err := t.base.RoundTrip(req.WithContext(reqCtx))
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	if resp != nil && resp.Body != nil {
		resp.Body = &cancelOnCloseReadCloser{
			ReadCloser: resp.Body,
			onClose: func() {
				stop()
				cancel()
			},
		}
	} else {
		stop()
		cancel()
	}
	return resp, nil
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	onClose func()
}

func (c *cancelOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.onClose()
	return err
}

func (shoutrrrHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionShoutrrr{})
}

func init() {
	DefaultRegistry().RegisterHandler(&shoutrrrHandler{})
}
