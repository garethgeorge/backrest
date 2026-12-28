package types

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

type discordHandler struct{}

func (discordHandler) Name() string {
	return "discord"
}

func (discordHandler) Execute(ctx context.Context, h *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error {
	payload, err := hookutil.RenderTemplateOrDefault(h.GetActionDiscord().GetTemplate(), hookutil.DefaultTemplate, vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	rawURL := h.GetActionDiscord().GetWebhookUrl()
	webhookURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding discord webhook URL: %w", err)
	}
	redactedURL := secret.RedactForLog(rawURL, webhookURL)

	l := hookLogger(logger)
	l.Sugar().Infof("Sending discord message to %s", redactedURL)
	l.Debug("Sending discord message", zap.String("payload", payload))

	type Message struct {
		Content string `json:"content"`
	}

	request := Message{
		Content: payload, // leading newline looks better in discord.
	}

	requestBytes, _ := json.Marshal(request)
	body, err := hookutil.PostRequestContext(ctx, webhookURL, "application/json", bytes.NewReader(requestBytes))
	if err != nil {
		return fmt.Errorf("sending discord message to %q: %w", redactedURL, secret.SanitizeError(err, webhookURL, redactedURL))
	}
	l.Debug("Discord response", zap.String("body", body))
	return nil
}

func (discordHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionDiscord{})
}

func (discordHandler) RequiredCapability() security.Capability {
	return security.CapNotificationHooks
}

func init() {
	DefaultRegistry().RegisterHandler(&discordHandler{})
}
