package env

import (
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func setBindAddressFlagForTest(t *testing.T, val string) {
	t.Helper()
	orig := *flagBindAddress
	*flagBindAddress = val
	t.Cleanup(func() {
		*flagBindAddress = orig
	})
}

func captureZapWarnings(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.WarnLevel)
	restore := zap.ReplaceGlobals(zap.New(core))
	t.Cleanup(restore)
	return logs
}

func TestBindAddress(t *testing.T) {
	tests := []struct {
		name           string
		flagVal        string
		envVal         string
		want           string
		wantWarnSubstr []string
	}{
		{
			name: "default when unset",
			want: "127.0.0.1:9898",
		},
		{
			name:   "numeric port preserves formatBindAddress behavior",
			envVal: "9898",
			want:   ":9898",
		},
		{
			name:   "all interfaces ipv4",
			envVal: "0.0.0.0:9898",
			want:   "0.0.0.0:9898",
		},
		{
			name:   "colon port",
			envVal: ":9898",
			want:   ":9898",
		},
		{
			name:   "all interfaces ipv6",
			envVal: "[::]:9898",
			want:   "[::]:9898",
		},
		{
			name:   "explicit localhost port",
			envVal: "127.0.0.1:8080",
			want:   "127.0.0.1:8080",
		},
		{
			name:   "kubernetes service-link tcp URL falls back to default with warning",
			envVal: "tcp://10.43.0.1:9898",
			want:   "127.0.0.1:9898",
			wantWarnSubstr: []string{
				"BACKREST_PORT",
				"tcp://10.43.0.1:9898",
				"Kubernetes",
				"--bind-address",
				"127.0.0.1:9898",
			},
		},
		{
			name:   "other URL scheme in BACKREST_PORT falls back to default with warning",
			envVal: "http://10.0.0.5:9898",
			want:   "127.0.0.1:9898",
			wantWarnSubstr: []string{
				"BACKREST_PORT",
				"http://10.0.0.5:9898",
				"--bind-address",
			},
		},
		{
			name:    "bind-address flag overrides kubernetes service-link BACKREST_PORT without warning",
			flagVal: "0.0.0.0:9898",
			envVal:  "tcp://10.43.0.1:9898",
			want:    "0.0.0.0:9898",
		},
		{
			name:    "bind-address flag numeric port",
			flagVal: "8080",
			envVal:  "0.0.0.0:9898",
			want:    ":8080",
		},
		{
			name:    "bind-address flag ipv6",
			flagVal: "[::]:8080",
			want:    "[::]:8080",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setBindAddressFlagForTest(t, tc.flagVal)
			t.Setenv(EnvVarBindAddress, tc.envVal)
			logs := captureZapWarnings(t)

			got := BindAddress()
			if got != tc.want {
				t.Fatalf("BindAddress() = %q, want %q", got, tc.want)
			}

			entries := logs.All()
			if len(tc.wantWarnSubstr) == 0 {
				if len(entries) != 0 {
					t.Fatalf("expected no warnings, got %v", entries)
				}
				return
			}

			if len(entries) != 1 {
				t.Fatalf("expected 1 warning, got %d (%v)", len(entries), entries)
			}
			msg := entries[0].Message
			for _, sub := range tc.wantWarnSubstr {
				if !strings.Contains(msg, sub) {
					t.Errorf("warning %q missing expected substring %q", msg, sub)
				}
			}
		})
	}
}

func TestFormatBindAddress(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "9898", want: ":9898"},
		{in: ":9898", want: ":9898"},
		{in: "0.0.0.0:9898", want: "0.0.0.0:9898"},
		{in: "127.0.0.1:9898", want: "127.0.0.1:9898"},
		{in: "[::]:9898", want: "[::]:9898"},
	}

	for _, tc := range tests {
		if got := formatBindAddress(tc.in); got != tc.want {
			t.Errorf("formatBindAddress(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
