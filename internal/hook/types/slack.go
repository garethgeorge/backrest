package types

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/secret"
	"go.uber.org/zap"
)

type slackHandler struct{}

func (slackHandler) Name() string {
	return "slack"
}

func (slackHandler) Descriptor() *v1.HookTypeDescriptor {
	return notificationDescriptor("actionSlack")
}

func (slackHandler) Execute(ctx context.Context, ev EdgeEvent, cmd *v1.Hook) error {
	payload, err := hookutil.RenderTemplateOrDefault(cmd.GetActionSlack().GetTemplate(), hookutil.DefaultTemplate, ev.Vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	rawURL := cmd.GetActionSlack().GetWebhookUrl()
	webhookURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding slack webhook URL: %w", err)
	}
	redactedURL := secret.RedactForLog(rawURL, webhookURL)

	l := logging.FromContext(ctx)

	var requestBytes []byte
	if isJSONObject(payload) {
		l.Sugar().Infof("Sending advanced slack message to %s", redactedURL)
		l.Sugar().Debugf("Sending advanced slack message: %s", payload)
		requestBytes = []byte(payload)
	} else {
		l.Sugar().Infof("Sending slack message to %s", redactedURL)
		l.Debug("Sending slack message", zap.String("payload", payload))
		request := struct {
			Text string `json:"text"`
		}{
			Text: "Backrest Notification\n" + payload,
		}
		requestBytes, _ = json.Marshal(request)
	}

	body, err := hookutil.PostRequestContext(ctx, webhookURL, "application/json", bytes.NewReader(requestBytes))
	if err != nil {
		return fmt.Errorf("sending slack message to %q: %w", redactedURL, secret.SanitizeError(err, webhookURL, redactedURL))
	}

	l.Debug("Slack response", zap.String("body", body))
	return nil
}

func isJSONObject(s string) bool {
	var obj map[string]any
	return json.Unmarshal([]byte(s), &obj) == nil && obj != nil
}

func (slackHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionSlack{})
}

func init() {
	DefaultRegistry().RegisterStateless(&slackHandler{})
}
