package types

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"unicode/utf16"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/secret"
	"go.uber.org/zap"
)

const telegramMaxUTF16Units = 4096

type telegramHandler struct{}

func (telegramHandler) Name() string {
	return "telegram"
}

func (telegramHandler) Descriptor() *v1.HookTypeDescriptor {
	return notificationDescriptor("actionTelegram")
}

func (telegramHandler) Execute(ctx context.Context, ev EdgeEvent, h *v1.Hook) error {
	t := h.GetActionTelegram()

	payload, err := hookutil.RenderTemplateOrDefault(t.GetTemplate(), hookutil.DefaultTemplate, ev.Vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}
	payload = truncateByWeight(payload, telegramMaxUTF16Units, messageTruncateSuffix, utf16.RuneLen)

	l := logging.FromContext(ctx)

	message := struct {
		ChatID    string `json:"chat_id"`
		Text      string `json:"text"`
		ParseMode string `json:"parse_mode"`
	}{
		ChatID:    t.GetChatId(),
		Text:      payload,
		ParseMode: "HTML",
	}

	l.Sugar().Infof("Sending telegram message to chat ID %s", t.GetChatId())
	l.Debug("Sending telegram message", zap.Any("message", message))

	b, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("json marshal: %w", err)
	}

	rawToken := t.GetBotToken()
	botToken, err := secret.Expand(rawToken)
	if err != nil {
		return fmt.Errorf("expanding telegram bot token: %w", err)
	}

	postUrl := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)

	body, err := hookutil.PostRequestContext(ctx, postUrl, "application/json", bytes.NewReader(b))
	if err != nil {
		redactedToken := secret.RedactForLog(rawToken, botToken)
		return fmt.Errorf("send telegram message: %w", secret.SanitizeError(err, botToken, redactedToken))
	}

	l.Sugar().Debugf("Telegram response: %s", body)

	return nil
}

func (telegramHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionTelegram{})
}

func init() {
	DefaultRegistry().RegisterStateless(&telegramHandler{})
}
