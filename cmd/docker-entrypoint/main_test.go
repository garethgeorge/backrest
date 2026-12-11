package main

import (
	"bytes"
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
