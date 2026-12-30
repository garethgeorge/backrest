package types

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/secret"
	"go.uber.org/zap"
)

type healthchecksHandler struct {
	client *http.Client
}

func (healthchecksHandler) Name() string {
	return "healthchecks"
}

func (healthchecksHandler) Descriptor() *v1.HookTypeDescriptor {
	return &v1.HookTypeDescriptor{
		ActionName:       "actionHealthchecks",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET,
		AllowedScopes:    slices.Clone(spec.ConcreteScopes),
		DefaultRepoScope: v1.Hook_SCOPE_FLOW,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
	}
}

var _ Normalizer = healthchecksHandler{}

func (healthchecksHandler) NormalizeLegacyConditions(h *v1.Hook) (bool, error) {
	scope, _, err := spec.CollapseBracketScope(spec.ConditionsToTriggers(h.Conditions), v1.Hook_SCOPE_UNSPECIFIED)
	if err != nil {
		return true, err
	}
	h.Triggers = []*v1.Hook_ScopeTrigger{{Scope: scope}}
	h.Conditions = nil
	return true, nil
}

func buildHealthchecksPingURL(baseURL string, edge v1.Hook_Edge) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parsing webhook URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("parsing webhook URL %q: missing scheme or host", baseURL)
	}

	var suffix string
	switch edge {
	case v1.Hook_EDGE_ENTER:
		suffix = "start"
	case v1.Hook_EDGE_EXIT_SUCCESS, v1.Hook_EDGE_EXIT_WARNING, v1.Hook_EDGE_EXIT_SKIPPED:
		suffix = ""
	case v1.Hook_EDGE_EXIT:
		suffix = "log"
	default:
		suffix = "fail"
	}

	if suffix != "" {
		u = u.JoinPath(suffix)
	}

	return u.String(), nil
}

func (h healthchecksHandler) Execute(ctx context.Context, ev EdgeEvent, cmd *v1.Hook) error {
	payload, err := hookutil.RenderTemplateOrDefault(cmd.GetActionHealthchecks().GetTemplate(), hookutil.DefaultTemplate, ev.Vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	l := logging.FromContext(ctx)
	rawURL := cmd.GetActionHealthchecks().GetWebhookUrl()
	baseURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding healthchecks webhook URL: %w", err)
	}
	redactedURL := secret.RedactForLog(rawURL, baseURL)
	l.Sugar().Infof("Sending healthchecks message to %s", redactedURL)
	l.Debug("Sending healthchecks message", zap.String("payload", payload))

	pingUrl, err := buildHealthchecksPingURL(baseURL, ev.Edge)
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

func init() {
	DefaultRegistry().RegisterStateless(&healthchecksHandler{})
}
