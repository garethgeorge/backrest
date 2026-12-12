package types

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

type healthchecksHandler struct {
	client *http.Client
}

func (healthchecksHandler) Name() string {
	return "healthchecks"
}

func buildHealthchecksPingURL(baseURL string, event v1.Hook_Condition) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parsing webhook URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("parsing webhook URL %q: missing scheme or host", baseURL)
	}

	var suffix string
	switch {
	case protoutil.IsStartCondition(event):
		suffix = "start"
	case protoutil.IsErrorCondition(event):
		suffix = "fail"
	case protoutil.IsLogCondition(event):
		suffix = "log"
	}

	if suffix != "" {
		u = u.JoinPath(suffix)
	}

	return u.String(), nil
}

func (h healthchecksHandler) Execute(ctx context.Context, cmd *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error {
	payload, err := hookutil.RenderTemplateOrDefault(cmd.GetActionHealthchecks().GetTemplate(), hookutil.DefaultTemplate, vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	l := hookLogger(logger)
	rawURL := cmd.GetActionHealthchecks().GetWebhookUrl()
	baseURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding healthchecks webhook URL: %w", err)
	}
	redactedURL := secret.RedactForLog(rawURL, baseURL)
	l.Sugar().Infof("Sending healthchecks message to %s", redactedURL)
	l.Debug("Sending healthchecks message", zap.String("payload", payload))

	pingUrl, err := buildHealthchecksPingURL(baseURL, event)
	if err != nil {
		return secret.SanitizeError(err, baseURL, redactedURL)
	}

	body, err := hookutil.PostRequestWithClient(ctx, h.client, pingUrl, "text/plain", bytes.NewBufferString(payload))
	if err != nil {
		err = secret.SanitizeError(err, pingUrl, redactedURL)
		err = secret.SanitizeError(err, baseURL, redactedURL)
		return fmt.Errorf("sending healthchecks message to %q: %w", redactedURL, err)
	}

	l.Debug("Healthchecks response", zap.String("body", body))
	return nil
}

func (healthchecksHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionHealthchecks{})
}

func (healthchecksHandler) RequiredCapability() security.Capability {
	return security.CapNotificationHooks
}

func init() {
	DefaultRegistry().RegisterHandler(&healthchecksHandler{})
}
