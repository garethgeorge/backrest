package types

import (
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestTelegramHandlerRegistration(t *testing.T) {
	// Test that the telegram handler is registered
	hook := &v1.Hook{
		Action: &v1.Hook_ActionTelegram{
			ActionTelegram: &v1.Hook_Telegram{
				BotToken: "test-token",
				ChatId:   "12345",
				Template: "test template",
			},
		},
	}

	handler, err := DefaultRegistry().GetHandler(hook)
	if err != nil {
		t.Fatalf("Failed to get telegram handler: %v", err)
	}

	if handler.Name() != "telegram" {
		t.Errorf("Expected handler name to be 'telegram', got '%s'", handler.Name())
	}
}

func TestTelegramUTF16Truncation(t *testing.T) {
	// 2100 emojis = 4200 UTF-16 code units (> 4096), even though rune count is only 2100.
	got := truncateByWeight("a"+strings.Repeat("🚀", 2100), telegramMaxUTF16Units, messageTruncateSuffix, utf16.RuneLen)
	units := len(utf16.Encode([]rune(got)))
	if !strings.HasSuffix(got, messageTruncateSuffix) || units > telegramMaxUTF16Units || !utf8.ValidString(got) {
		t.Fatalf("telegram truncate utf16=%d valid=%v suffix=%v", units, utf8.ValidString(got), strings.HasSuffix(got, messageTruncateSuffix))
	}
}
