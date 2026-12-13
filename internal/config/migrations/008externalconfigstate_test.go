package migrations

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestMigration008ExternalConfigState(t *testing.T) {
	t.Parallel()

	t.Run("standard config untouched", func(t *testing.T) {
		t.Parallel()
		cfg := &v1.Config{
			Version: 7,
			Repos: []*v1.Repo{
				{Id: "repo1", Guid: "guid1"},
			},
		}
		if err := ApplyMigrations(cfg); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}
		if cfg.Version != CurrentVersion {
			t.Fatalf("Version = %d, want %d", cfg.Version, CurrentVersion)
		}
		if cfg.GetStorageMode() != v1.Config_STORAGE_MODE_STANDARD {
			t.Fatalf("StorageMode = %v, want STORAGE_MODE_STANDARD", cfg.GetStorageMode())
		}
		if cfg.Repos[0].GetGuidUriHash() != "" {
			t.Fatalf("expected empty GuidUriHash, got %q", cfg.Repos[0].GetGuidUriHash())
		}
	})

	t.Run("empty externalConfigState becomes external overlay mode", func(t *testing.T) {
		t.Parallel()
		cfg := &v1.Config{
			Version:             7,
			ExternalConfigState: &v1.ExternalConfigState{},
		}
		if err := ApplyMigrations(cfg); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}
		if cfg.GetStorageMode() != v1.Config_STORAGE_MODE_EXTERNAL_OVERLAY {
			t.Fatalf("StorageMode = %v, want STORAGE_MODE_EXTERNAL_OVERLAY", cfg.GetStorageMode())
		}
		if cfg.ExternalConfigState != nil {
			t.Fatalf("expected ExternalConfigState cleared, got %+v", cfg.ExternalConfigState)
		}
	})

	t.Run("migrates repoUriHashes onto matching repos and clears deprecated field", func(t *testing.T) {
		t.Parallel()
		cfg := &v1.Config{
			Version: 7,
			Repos: []*v1.Repo{
				{Id: "repo1", Guid: "guid1"},
				{Id: "repo2", Guid: "guid2", GuidUriHash: "already-set"},
				{Id: "repo3", Guid: "guid3"},
			},
			ExternalConfigState: &v1.ExternalConfigState{
				RepoUriHashes: map[string]string{
					"repo1":        "hash-1",
					"repo2":        "hash-2-stale",
					"deleted-repo": "hash-orphan",
				},
			},
		}
		if err := ApplyMigrations(cfg); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}
		if cfg.GetStorageMode() != v1.Config_STORAGE_MODE_EXTERNAL_OVERLAY {
			t.Fatalf("StorageMode = %v, want STORAGE_MODE_EXTERNAL_OVERLAY", cfg.GetStorageMode())
		}
		if cfg.ExternalConfigState != nil {
			t.Fatalf("expected ExternalConfigState cleared, got %+v", cfg.ExternalConfigState)
		}
		if got := cfg.Repos[0].GetGuidUriHash(); got != "hash-1" {
			t.Fatalf("repo1 GuidUriHash = %q, want hash-1", got)
		}
		if got := cfg.Repos[1].GetGuidUriHash(); got != "already-set" {
			t.Fatalf("repo2 GuidUriHash = %q, want already-set", got)
		}
		if got := cfg.Repos[2].GetGuidUriHash(); got != "" {
			t.Fatalf("repo3 GuidUriHash = %q, want empty", got)
		}
	})
}
