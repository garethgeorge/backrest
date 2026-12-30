package types

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDiscordTruncation(t *testing.T) {
	got := truncateByWeight(strings.Repeat("🚀", 2100), discordMaxRunes, messageTruncateSuffix, func(rune) int { return 1 })
	if !strings.HasSuffix(got, messageTruncateSuffix) || utf8.RuneCountInString(got) != discordMaxRunes || !utf8.ValidString(got) {
		t.Fatalf("discord truncate runes=%d valid=%v suffix=%v", utf8.RuneCountInString(got), utf8.ValidString(got), strings.HasSuffix(got, messageTruncateSuffix))
	}
}

func TestSlackIsJSONObject(t *testing.T) {
	for _, nonObj := range []string{`"quoted"`, `123`, `true`, `null`, `[1,2]`} {
		if isJSONObject(nonObj) {
			t.Fatalf("expected %s not to be treated as JSON object", nonObj)
		}
	}
	if !isJSONObject(`{"blocks":[{"type":"divider"}]}`) {
		t.Fatal("expected JSON object to return true")
	}
}
