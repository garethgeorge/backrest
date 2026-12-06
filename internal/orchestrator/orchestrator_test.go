package orchestrator

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"google.golang.org/protobuf/proto"
)

func TestAutoInitializeRepos(t *testing.T) {
	t.Parallel()

	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  4,
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id:  "test",
						Uri: t.TempDir(),
						Flags: []string{
							"--no-cache",
							"--insecure-no-password",
						},
						AutoInitialize: true,
					},
				},
			},
		},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	_, err = NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}

	if err != nil {
		t.Fatalf("failed to construct orchestrator: %v", err)
	}

	newConfig, _ := configMgr.Get()

	if newConfig.Repos[0].Guid == "" {
		t.Fatalf("expected repo guid to be set")
	}
	if newConfig.Repos[0].AutoInitialize {
		t.Fatalf("expected repo auto-initialize to be false")
	}
}

func TestRefreshConfigInvalidatesCachedRepoOrchestrator(t *testing.T) {
	t.Parallel()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	oldURI := t.TempDir()
	newURI := t.TempDir()

	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  4,
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id:       "repo1",
						Guid:     guid,
						Uri:      oldURI,
						Password: "test",
						Flags:    []string{"--no-cache"},
					},
				},
			},
		},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	orch, err := NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}

	oldOrch, err := orch.GetRepoOrchestrator("repo1")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(old) error = %v", err)
	}
	if oldOrch.Config().GetUri() != oldURI {
		t.Fatalf("expected initial URI %q, got %q", oldURI, oldOrch.Config().GetUri())
	}

	if err := configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		updated := proto.Clone(cfg).(*v1.Config)
		updated.Repos[0].Uri = newURI
		return updated, nil
	}); err != nil {
		t.Fatalf("configMgr.Transform() error = %v", err)
	}

	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig() error = %v", err)
	}

	newOrch, err := orch.GetRepoOrchestrator("repo1")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(new) error = %v", err)
	}
	if newOrch == oldOrch {
		t.Fatalf("expected RefreshConfig to evict cached RepoOrchestrator")
	}
	if newOrch.Config().GetUri() != newURI {
		t.Fatalf("expected refreshed URI %q, got %q", newURI, newOrch.Config().GetUri())
	}
}
