package types

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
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

func (shoutrrrHandler) Descriptor() *v1.HookTypeDescriptor {
	return notificationDescriptor("actionShoutrrr")
}

func (s shoutrrrHandler) Execute(ctx context.Context, ev EdgeEvent, h *v1.Hook) error {
	if ctx == nil {
		ctx = context.Background()
	}

	payload, err := hookutil.RenderTemplateOrDefault(h.GetActionShoutrrr().GetTemplate(), hookutil.DefaultTemplate, ev.Vars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	l := logging.FromContext(ctx)
	rawURL := h.GetActionShoutrrr().GetShoutrrrUrl()
	expandedURL, err := secret.Expand(rawURL)
	if err != nil {
		return fmt.Errorf("expanding shoutrrr URL: %w", err)
	}
	redactedURL := secret.RedactForLog(rawURL, expandedURL)

	l.Sugar().Infof("Sending shoutrrr message to %s", redactedURL)
	l.Debug("Sending shoutrrr message", zap.String("payload", payload))

	timeout := s.timeout
	if timeout <= 0 {
		timeout = hookutil.DefaultRequestTimeout
	}

	sender, err := shoutrrr.CreateSenderWithOptions(shoutrrrtypes.SenderOptions{
		HTTPClient: s.client,
		Timeout:    timeout,
	}, expandedURL)
	if err != nil {
		return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, secret.SanitizeError(err, expandedURL, redactedURL))
	}

	if err := errors.Join(sender.SendContext(ctx, payload, nil)...); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, ctx.Err())
		}
		return fmt.Errorf("sending shoutrrr message to %q: %w", redactedURL, secret.SanitizeError(err, expandedURL, redactedURL))
	}
	return nil
}

func (shoutrrrHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionShoutrrr{})
}

func init() {
	DefaultRegistry().RegisterStateless(&shoutrrrHandler{})
}
