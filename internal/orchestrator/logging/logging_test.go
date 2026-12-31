package logging

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestLoggerTimestampOffset(t *testing.T) {
	// zap stamps entries with time.Now(), which uses time.Local.
	origLocal := time.Local
	t.Cleanup(func() { time.Local = origLocal })

	tests := []struct {
		name string
		loc  *time.Location
		want string
	}{
		{"utc", time.UTC, "Z"},
		{"ahead of utc", time.FixedZone("CET", 60*60), "+01:00"},
		{"behind utc", time.FixedZone("NST", -(3*60+30)*60), "-03:30"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			time.Local = tc.loc

			var buf bytes.Buffer
			Logger(ContextWithWriter(context.Background(), &buf), "").Info("hello")

			timestamp, _, _ := strings.Cut(buf.String(), "\t")
			if got := strings.TrimLeft(timestamp, "0123456789:."); got != tc.want {
				t.Errorf("timestamp %q has offset %q, want %q", timestamp, got, tc.want)
			}
		})
	}
}
