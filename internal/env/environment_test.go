package env

import (
	"flag"
	"reflect"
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

func TestSecurityEnvAndFlags(t *testing.T) {
	t.Run("reads env vars and splits comma lists", func(t *testing.T) {
		t.Setenv(EnvVarSecurityProfile, "hardened")
		t.Setenv(EnvVarSecurityAllow, " docker_write , file_secrets ")
		t.Setenv(EnvVarSecurityDeny, "command_hooks")
		t.Setenv(EnvVarAllowedPaths, "/userdata, /media")
		t.Setenv(EnvVarWritablePaths, "/restore")
		t.Setenv(EnvVarDeniedPaths, "/userdata/private")
		t.Setenv(EnvVarSecretDirs, "/etc/secrets, /run/custom")

		if got := SecurityProfile(); got != "hardened" {
			t.Fatalf("SecurityProfile() = %q, want hardened", got)
		}
		if got := SecurityAllow(); !reflect.DeepEqual(got, []string{"docker_write", "file_secrets"}) {
			t.Fatalf("SecurityAllow() = %v", got)
		}
		if got := SecurityDeny(); !reflect.DeepEqual(got, []string{"command_hooks"}) {
			t.Fatalf("SecurityDeny() = %v", got)
		}
		if got := AllowedPaths(); !reflect.DeepEqual(got, []string{"/userdata", "/media"}) {
			t.Fatalf("AllowedPaths() = %v", got)
		}
		if got := WritablePaths(); !reflect.DeepEqual(got, []string{"/restore"}) {
			t.Fatalf("WritablePaths() = %v", got)
		}
		if got := DeniedPaths(); !reflect.DeepEqual(got, []string{"/userdata/private"}) {
			t.Fatalf("DeniedPaths() = %v", got)
		}
		if got := SecretDirs(); !reflect.DeepEqual(got, []string{"/etc/secrets", "/run/custom"}) {
			t.Fatalf("SecretDirs() = %v", got)
		}
	})

	t.Run("flags override env vars", func(t *testing.T) {
		t.Setenv(EnvVarSecurityProfile, "hardened")
		t.Setenv(EnvVarWritablePaths, "/env-restore")

		origProf := *flagSecurityProfile
		origWritable := *flagWritablePaths
		*flagSecurityProfile = "strict"
		*flagWritablePaths = "/flag-restore"
		t.Cleanup(func() {
			*flagSecurityProfile = origProf
			*flagWritablePaths = origWritable
		})

		if got := SecurityProfile(); got != "strict" {
			t.Fatalf("SecurityProfile() = %q, want strict", got)
		}
		if got := WritablePaths(); !reflect.DeepEqual(got, []string{"/flag-restore"}) {
			t.Fatalf("WritablePaths() = %v, want [/flag-restore]", got)
		}
	})
}
