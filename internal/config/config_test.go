package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"google.golang.org/protobuf/proto"
)

func TestMigrationsOnDefaultConfig(t *testing.T) {
	config := NewDefaultConfig()
	t.Logf("config: %v", config)
	err := migrations.ApplyMigrations(config)
	if err != nil {
		t.Errorf("ApplyMigrations() error = %v, want nil", err)
	}

	if config.Version != migrations.CurrentVersion {
		t.Errorf("ApplyMigrations() config.Version = %v, want %v", config.Version, migrations.CurrentVersion)
	}
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()

	testRepo := &v1.Repo{
		Id:       "test-repo",
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      "/tmp/test",
		Password: "test",
		PrunePolicy: &v1.PrunePolicy{
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyDays{
					MaxFrequencyDays: 14,
				},
			},
		},
	}

	testPlan := &v1.Plan{
		Id:    "test-plan",
		Repo:  "test-repo",
		Paths: []string{"/tmp/foo"},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_Cron{
				Cron: "0 0 * * *",
			},
		},
	}

	tests := []struct {
		name            string
		config          *v1.Config
		wantErr         bool
		wantErrContains string
		store           ConfigStore
	}{
		{
			name:   "default config",
			config: NewDefaultConfig(),
			store:  &ConfigManager{Store: &JsonFileStore{Path: dir + "/default-config.json"}},
		},
		{
			name: "simple valid config",
			config: &v1.Config{
				Repos: []*v1.Repo{testRepo},
				Plans: []*v1.Plan{testPlan},
			},
			store: &ConfigManager{Store: &JsonFileStore{Path: dir + "/valid-config.json"}},
		},
		{
			name: "plan references non-existent repo",
			config: &v1.Config{
				Plans: []*v1.Plan{testPlan},
			},
			store:           &ConfigManager{Store: &JsonFileStore{Path: dir + "/invalid-config.json"}},
			wantErr:         true,
			wantErrContains: "repo \"test-repo\" not found",
		},
		{
			name: "repo with duplicate id",
			config: &v1.Config{
				Repos: []*v1.Repo{
					testRepo,
					testRepo,
				},
			},
			store:           &ConfigManager{Store: &JsonFileStore{Path: dir + "/invalid-config2.json"}},
			wantErr:         true,
			wantErrContains: "repo test-repo: duplicate id",
		},
		{
			name: "plan with bad cron",
			config: &v1.Config{
				Repos: []*v1.Repo{
					testRepo,
				},
				Plans: []*v1.Plan{
					{
						Id:    "test-plan",
						Repo:  "test-repo",
						Paths: []string{"/tmp/foo"},
						Schedule: &v1.Schedule{
							Schedule: &v1.Schedule_Cron{
								Cron: "bad cron",
							},
						},
					},
				},
			},
			store:           &ConfigManager{Store: &JsonFileStore{Path: dir + "/invalid-config3.json"}},
			wantErr:         true,
			wantErrContains: "invalid cron \"bad cron\"",
		},
		{
			name: "plan with bad interval days",
			config: &v1.Config{
				Repos: []*v1.Repo{
					testRepo,
				},
				Plans: []*v1.Plan{
					{
						Id:    "test-plan",
						Repo:  "test-repo",
						Paths: []string{"/tmp/foo"},
						Schedule: &v1.Schedule{
							Schedule: &v1.Schedule_MaxFrequencyDays{
								MaxFrequencyDays: 0,
							},
						},
					},
				},
			},
			store:           &ConfigManager{Store: &JsonFileStore{Path: dir + "/invalid-config3.json"}},
			wantErr:         true,
			wantErrContains: "invalid max frequency days",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.store.Update(tc.config)
			if (err != nil) != tc.wantErr {
				t.Errorf("Config.Update() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.wantErrContains != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrContains)) {
				t.Errorf("Config.Update() error = %v, wantErrContains %v", err, tc.wantErrContains)
			}

			if err == nil {
				config, err := tc.store.Get()
				if err != nil {
					t.Errorf("Config.Get() error = %v, wantErr nil", err)
				}

				if !proto.Equal(config, tc.config) {
					t.Errorf("Config.Get() = %v, want %v", config, tc.config)
				}
			}
		})
	}
}

func TestJsonFileStorePermissionsAndBackups(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath, manualBak := filepath.Join(dir, "config[1].json"), filepath.Join(dir, "config[1].json.bak.0-keep")
	_ = os.WriteFile(cfgPath, []byte(`{"instance":"seed"}`), 0o644)
	_ = os.WriteFile(manualBak, []byte(`manual`), 0o600)
	store := &JsonFileStore{Path: cfgPath}
	for i := 1; i <= configKeepVersions+3; i++ {
		cfg := NewDefaultConfig()
		cfg.Modno = int32(i)
		if err := store.Update(cfg); err != nil {
			t.Fatalf("Update %d: %v", i, err)
		}
	}
	if _, err := os.Stat(manualBak); err != nil {
		t.Fatalf("manual backup removed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	prefix, bakCount := filepath.Base(cfgPath)+".bak.", 0
	for _, e := range entries {
		isBak := strings.HasPrefix(e.Name(), prefix) && isBackupTimestamp(strings.TrimPrefix(e.Name(), prefix))
		if isBak {
			bakCount++
		}
		if runtime.GOOS != "windows" && (e.Name() == filepath.Base(cfgPath) || isBak) {
			if info, err := e.Info(); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s mode=%o err=%v, want 0600", e.Name(), info.Mode().Perm(), err)
			}
		}
	}
	if bakCount != configKeepVersions {
		t.Errorf("retained backups=%d, want %d", bakCount, configKeepVersions)
	}
}
