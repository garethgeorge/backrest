package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"testing"
)

func TestApplyDockerEnvDefaults(t *testing.T) {
	tests := []struct {
		name           string
		initialEnv     map[string]string
		wantEnv        map[string]string
		wantWarnSubstr []string
		wantNoWarn     bool
	}{
		{
			name:       "applies all defaults when unset",
			initialEnv: map[string]string{},
			wantEnv: map[string]string{
				"BACKREST_PORT":   "0.0.0.0:9898",
				"BACKREST_DATA":   "/data",
				"BACKREST_CONFIG": "/config/config.json",
				"XDG_CACHE_HOME":  "/cache",
				"TMPDIR":          "/tmp",
			},
			wantNoWarn: true,
		},
		{
			name: "preserves explicit numeric BACKREST_PORT",
			initialEnv: map[string]string{
				"BACKREST_PORT": "9898",
			},
			wantEnv: map[string]string{
				"BACKREST_PORT":   "9898",
				"BACKREST_DATA":   "/data",
				"BACKREST_CONFIG": "/config/config.json",
				"XDG_CACHE_HOME":  "/cache",
				"TMPDIR":          "/tmp",
			},
			wantNoWarn: true,
		},
		{
			name: "preserves explicit host:port and ipv6 BACKREST_PORT",
			initialEnv: map[string]string{
				"BACKREST_PORT": "[::]:8080",
				"BACKREST_DATA": "/custom/data",
			},
			wantEnv: map[string]string{
				"BACKREST_PORT":   "[::]:8080",
				"BACKREST_DATA":   "/custom/data",
				"BACKREST_CONFIG": "/config/config.json",
				"XDG_CACHE_HOME":  "/cache",
				"TMPDIR":          "/tmp",
			},
			wantNoWarn: true,
		},
		{
			name: "overrides kubernetes service-link BACKREST_PORT with docker default",
			initialEnv: map[string]string{
				"BACKREST_PORT": "tcp://10.43.0.1:9898",
				"BACKREST_DATA": "/custom/data",
			},
			wantEnv: map[string]string{
				"BACKREST_PORT":   "0.0.0.0:9898",
				"BACKREST_DATA":   "/custom/data",
				"BACKREST_CONFIG": "/config/config.json",
				"XDG_CACHE_HOME":  "/cache",
				"TMPDIR":          "/tmp",
			},
			wantWarnSubstr: []string{
				"Warning:",
				"BACKREST_PORT",
				"tcp://10.43.0.1:9898",
				"Kubernetes",
				"0.0.0.0:9898",
				"--bind-address",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			envMap := maps.Clone(tc.initialEnv)
			var stderr bytes.Buffer

			err := applyDockerEnvDefaults(
				func(k string) string { return envMap[k] },
				func(k, v string) error {
					envMap[k] = v
					return nil
				},
				&stderr,
			)
			if err != nil {
				t.Fatalf("applyDockerEnvDefaults() error: %v", err)
			}

			for k, want := range tc.wantEnv {
				if got := envMap[k]; got != want {
					t.Errorf("env[%q] = %q, want %q", k, got, want)
				}
			}

			out := stderr.String()
			if tc.wantNoWarn && strings.Contains(out, "Warning:") {
				t.Errorf("expected no warning on stderr, got:\n%s", out)
			}
			for _, sub := range tc.wantWarnSubstr {
				if !strings.Contains(out, sub) {
					t.Errorf("stderr missing %q, got:\n%s", sub, out)
				}
			}
		})
	}
}

func TestApplyFileEnvVars(t *testing.T) {
	files := map[string]string{
		"/run/secrets/pw":     "hunter2\n",
		"/run/secrets/key":    "AKIA123\r\n",
		"/run/secrets/other":  "other",
		"/run/secrets/broken": "",
	}
	readFile := func(p string) (string, error) {
		if p == "/run/secrets/denied" {
			return "", fmt.Errorf("open %q: %w", p, fs.ErrPermission)
		}
		v, ok := files[p]
		if !ok {
			return "", fmt.Errorf("open %q: %w", p, fs.ErrNotExist)
		}
		return v, nil
	}

	tests := []struct {
		name    string
		environ []string
		initial map[string]string
		want    map[string]string
		absent  []string
		wantErr bool
	}{
		{
			name:    "sets variable from file and strips trailing newline",
			environ: []string{"DB_PASSWORD_FILE=/run/secrets/pw", "AWS_SECRET_ACCESS_KEY_FILE=/run/secrets/key"},
			want: map[string]string{
				"DB_PASSWORD":           "hunter2",
				"AWS_SECRET_ACCESS_KEY": "AKIA123",
			},
		},
		{
			name:    "explicit variable wins over file",
			environ: []string{"DB_PASSWORD_FILE=/run/secrets/pw"},
			initial: map[string]string{"DB_PASSWORD": "direct"},
			want:    map[string]string{"DB_PASSWORD": "direct"},
		},
		{
			name:    "empty variable is filled from file",
			environ: []string{"MY_SECRET_FILE=/run/secrets/other"},
			initial: map[string]string{"MY_SECRET": ""},
			want:    map[string]string{"MY_SECRET": "other"},
		},
		{
			name:    "native RESTIC_PASSWORD_FILE is left alone",
			environ: []string{"RESTIC_PASSWORD_FILE=/run/secrets/pw"},
			absent:  []string{"RESTIC_PASSWORD"},
		},
		{
			name:    "native RUSTIC_PASSWORD_FILE is left alone",
			environ: []string{"RUSTIC_PASSWORD_FILE=/run/secrets/pw"},
			absent:  []string{"RUSTIC_PASSWORD"},
		},
		{
			name:    "missing file is skipped, not an error",
			environ: []string{"SSL_CERT_FILE=/etc/ssl/certs/absent.pem"},
			absent:  []string{"SSL_CERT"},
		},
		{
			name:    "unreadable file is an error",
			environ: []string{"DB_PASSWORD_FILE=/run/secrets/denied"},
			absent:  []string{"DB_PASSWORD"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			envMap := maps.Clone(tc.initial)
			if envMap == nil {
				envMap = map[string]string{}
			}
			err := applyFileEnvVars(
				tc.environ,
				readFile,
				func(k, v string) error { envMap[k] = v; return nil },
				func(k string) string { return envMap[k] },
			)
			if (err != nil) != tc.wantErr {
				t.Fatalf("applyFileEnvVars() error = %v, wantErr %v", err, tc.wantErr)
			}
			for k, want := range tc.want {
				if got := envMap[k]; got != want {
					t.Errorf("env[%q] = %q, want %q", k, got, want)
				}
			}
			for _, k := range tc.absent {
				if v, ok := envMap[k]; ok {
					t.Errorf("env[%q] = %q, want unset", k, v)
				}
			}
		})
	}
}
