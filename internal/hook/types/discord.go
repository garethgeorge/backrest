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

const discordMaxRunes = 2000
const messageTruncateSuffix = "\n... (truncated)"

func truncateByWeight(s string, maxWeight int, suffix string, weight func(rune) int) string {
	sw := 0
	for _, r := range suffix {
		sw += weight(r)
	}
	if sw >= maxWeight {
		suffix, sw = "", 0
	}
	limit, used, cut := maxWeight-sw, 0, -1
	for i, r := range s {
		if used += weight(r); used > limit && cut < 0 {
			cut = i
		}
		if used > maxWeight {
			return s[:cut] + suffix
		}
	}
	return s
}

type discordHandler struct{}

func (discordHandler) Name() string {
	return "discord"
}

func (discordHandler) Descriptor() *v1.HookTypeDescriptor {
	return notificationDescriptor("actionDiscord")
}

func (discordHandler) Execute(ctx context.Context, ev EdgeEvent, h *v1.Hook) error {
	payload, err := hookutil.RenderTemplateOrDefault(h.GetActionDiscord().GetTemplate(), hookutil.DefaultTemplate, ev.Vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}
	payload = truncateByWeight(payload, discordMaxRunes, messageTruncateSuffix, func(rune) int { return 1 })

	rawURL := h.GetActionDiscord().GetWebhookUrl()
	webhookURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding discord webhook URL: %w", err)
	}
	redactedURL := secret.RedactForLog(rawURL, webhookURL)

	l := logging.FromContext(ctx)
	l.Sugar().Infof("Sending discord message to %s", redactedURL)
	l.Debug("Sending discord message", zap.String("payload", payload))

	type Message struct {
		Content string `json:"content"`
	}

	request := Message{
		Content: payload,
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

func init() {
	DefaultRegistry().RegisterStateless(&discordHandler{})
}
