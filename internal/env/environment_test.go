package env

import (
	"flag"
	"strings"
	"testing"
	"time"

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

func TestEnableRustic(t *testing.T) {
	t.Run("default false", func(t *testing.T) {
		t.Setenv(EnvVarEnableRustic, "")
		t.Setenv(EnvVarRusticBinPath, "")
		if EnableRustic() {
			t.Fatalf("expected EnableRustic() to be false by default")
		}
	})

	t.Run("env true", func(t *testing.T) {
		t.Setenv(EnvVarEnableRustic, "true")
		t.Setenv(EnvVarRusticBinPath, "")
		if !EnableRustic() {
			t.Fatalf("expected EnableRustic() to be true when %s=true", EnvVarEnableRustic)
		}
	})

	t.Run("env invalid returns false", func(t *testing.T) {
		t.Setenv(EnvVarEnableRustic, "not-a-bool")
		t.Setenv(EnvVarRusticBinPath, "")
		if EnableRustic() {
			t.Fatalf("expected EnableRustic() to be false for invalid env value")
		}
	})

	t.Run("rustic bin path implicitly enables rustic", func(t *testing.T) {
		t.Setenv(EnvVarEnableRustic, "")
		t.Setenv(EnvVarRusticBinPath, "/custom/rustic")
		if !EnableRustic() {
			t.Fatalf("expected EnableRustic() to be true when %s is set", EnvVarRusticBinPath)
		}
	})

	t.Run("explicit env false overrides rustic bin path", func(t *testing.T) {
		t.Setenv(EnvVarEnableRustic, "false")
		t.Setenv(EnvVarRusticBinPath, "/custom/rustic")
		if EnableRustic() {
			t.Fatalf("expected %s=false to override implicit enable from %s", EnvVarEnableRustic, EnvVarRusticBinPath)
		}
	})

	t.Run("flag overrides env", func(t *testing.T) {
		t.Setenv(EnvVarEnableRustic, "true")

		// Save/restore flag state: note flag.Visit still sees enable-rustic visited afterwards,
		// so keep this subtest last.
		orig := *flagEnableRustic
		t.Cleanup(func() {
			_ = flag.Set("enable-rustic", "false")
			*flagEnableRustic = orig
		})

		if err := flag.Set("enable-rustic", "false"); err != nil {
			t.Fatalf("flag.Set failed: %v", err)
		}
		if EnableRustic() {
			t.Fatalf("expected explicit --enable-rustic=false flag to override env")
		}

		if err := flag.Set("enable-rustic", "true"); err != nil {
			t.Fatalf("flag.Set failed: %v", err)
		}
		t.Setenv(EnvVarEnableRustic, "false")
		if !EnableRustic() {
			t.Fatalf("expected explicit --enable-rustic=true flag to override env")
		}
	})
}

func TestRusticBinPath(t *testing.T) {
	t.Run("env var", func(t *testing.T) {
		t.Setenv(EnvVarRusticBinPath, "/custom/rustic")
		if got := RusticBinPath(); got != "/custom/rustic" {
			t.Fatalf("RusticBinPath() = %q, want %q", got, "/custom/rustic")
		}
	})

	t.Run("flag overrides env", func(t *testing.T) {
		t.Setenv(EnvVarRusticBinPath, "/env/rustic")
		orig := *flagRusticBinPath
		*flagRusticBinPath = "/flag/rustic"
		t.Cleanup(func() {
			*flagRusticBinPath = orig
		})

		if got := RusticBinPath(); got != "/flag/rustic" {
			t.Fatalf("RusticBinPath() = %q, want %q", got, "/flag/rustic")
		}
	})
}

func TestExternalConfigPathEnv(t *testing.T) {
	t.Run("ExternalConfigPath flag overrides env", func(t *testing.T) {
		t.Setenv(EnvVarExternalConfigPath, "/env/ext.json")
		if got := ExternalConfigPath(); got != "/env/ext.json" {
			t.Fatalf("ExternalConfigPath() = %q, want /env/ext.json", got)
		}
		orig := *flagExternalConfigPath
		*flagExternalConfigPath = "/flag/ext.json"
		t.Cleanup(func() { *flagExternalConfigPath = orig })
		if got := ExternalConfigPath(); got != "/flag/ext.json" {
			t.Fatalf("ExternalConfigPath() = %q, want /flag/ext.json", got)
		}
	})
}

func TestAuthSessionDuration(t *testing.T) {
	const week = 7 * 24 * time.Hour
	tests := []struct {
		name     string
		env      string
		want     time.Duration
		wantWarn bool
	}{
		{"unset", "", week, false},
		{"hours", "720h", 720 * time.Hour, false},
		{"mixed units", "1h30m", 90 * time.Minute, false},
		{"zero", "0s", week, true},
		{"negative", "-5h", week, true},
		{"no unit", "720", week, true},
		{"unknown unit", "30d", week, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvVarAuthSessionDuration, tt.env)
			logs := captureZapWarnings(t)

			if got := AuthSessionDuration(); got != tt.want {
				t.Errorf("AuthSessionDuration() = %v, want %v", got, tt.want)
			}
			if gotWarn := logs.Len() > 0; gotWarn != tt.wantWarn {
				t.Errorf("warned = %v, want %v", gotWarn, tt.wantWarn)
			}
		})
	}
}

func TestSnapshotCacheSizes(t *testing.T) {
	tests := []struct {
		name         string
		listings     string
		diffs        string
		wantListings int
		wantDiffs    int
	}{
		{"defaults", "", "", 512, 32},
		{"custom", "1000", "64", 1000, 64},
		{"zero disables", "0", "0", 0, 0},
		{"invalid falls back", "abc", "-5", 512, 32},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvVarSnapshotCacheListings, tc.listings)
			t.Setenv(EnvVarSnapshotCacheDiffs, tc.diffs)
			if got := SnapshotCacheListings(); got != tc.wantListings {
				t.Errorf("SnapshotCacheListings() = %d, want %d", got, tc.wantListings)
			}
			if got := SnapshotCacheDiffs(); got != tc.wantDiffs {
				t.Errorf("SnapshotCacheDiffs() = %d, want %d", got, tc.wantDiffs)
			}
		})
	}
}

func TestSnapshotCacheSizesFlagOverridesEnv(t *testing.T) {
	orig := [2]int{*flagSnapshotCacheListings, *flagSnapshotCacheDiffs}
	t.Cleanup(func() {
		*flagSnapshotCacheListings, *flagSnapshotCacheDiffs = orig[0], orig[1]
	})
	t.Setenv(EnvVarSnapshotCacheListings, "100")
	t.Setenv(EnvVarSnapshotCacheDiffs, "10")

	*flagSnapshotCacheListings, *flagSnapshotCacheDiffs = 7, 0
	if got := SnapshotCacheListings(); got != 7 {
		t.Errorf("flag should override env: SnapshotCacheListings() = %d, want 7", got)
	}
	if got := SnapshotCacheDiffs(); got != 0 {
		t.Errorf("flag value 0 should disable the cache: SnapshotCacheDiffs() = %d, want 0", got)
	}

	// -1 means "flag not set": fall back to the environment variable.
	*flagSnapshotCacheListings, *flagSnapshotCacheDiffs = -1, -1
	if got := SnapshotCacheListings(); got != 100 {
		t.Errorf("SnapshotCacheListings() = %d, want 100 from env", got)
	}
	if got := SnapshotCacheDiffs(); got != 10 {
		t.Errorf("SnapshotCacheDiffs() = %d, want 10 from env", got)
	}
}
