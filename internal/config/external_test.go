package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestLoadExternalConfigValidation(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	writeTempJSON := func(t *testing.T, content string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "external.json")
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("valid declarative config with secret refs and omitted guid/version/modno", func(t *testing.T) {
		p := writeTempJSON(t, `{
			"instance": "prod-host",
			"auth": {
				"users": [
					{"name": "admin", "passwordBcrypt": "${file:/run/secrets/admin_bcrypt}"}
				]
			},
			"repos": [
				{
					"id": "b2",
					"uri": "b2:bucket:/prod",
					"password": "${file:/run/secrets/repo_pw}",
					"autoInitialize": true,
					"hooks": [
						{"conditions": ["CONDITION_ANY_ERROR"], "actionDiscord": {"webhookUrl": "${DISCORD_URL}"}}
					]
				},
				{
					"id": "existing-pinned",
					"uri": "/mnt/backup",
					"guid": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"autoInitialize": true
				}
			],
			"plans": [
				{
					"id": "daily",
					"repo": "b2",
					"paths": ["/var/lib/data"],
					"schedule": {"cron": "0 2 * * *"}
				}
			]
		}`)

		cfg, err := LoadExternalConfig(p)
		if err != nil {
			t.Fatalf("LoadExternalConfig() unexpected error: %v", err)
		}
		if cfg.Instance != "prod-host" || len(cfg.Repos) != 2 || len(cfg.Plans) != 1 {
			t.Fatalf("unexpected parsed config: %+v", cfg)
		}
	})

	tests := []struct {
		name           string
		json           string
		errContains    string
		failAtReconcile bool
	}{
		{
			name:        "rejects unknown JSON fields strictly",
			json:        `{"instance": "prod", "autoInit": true}`,
			errContains: "unknown field",
		},
		{
			name:        "rejects runtime-owned modno",
			json:        `{"instance": "prod", "modno": 5}`,
			errContains: `"modno" is runtime-owned`,
		},
		{
			name:        "rejects runtime-owned version",
			json:        `{"instance": "prod", "version": 6}`,
			errContains: `"version" is runtime-owned`,
		},
		{
			name:        "rejects runtime-owned sync.identity",
			json:        `{"instance": "prod", "sync": {"identity": {"keyId": "` + id.Keyid + `"}}}`,
			errContains: `"sync.identity" is runtime-owned`,
		},
		{
			name:        "rejects disallowed sync.pairingTokens",
			json:        `{"instance": "prod", "sync": {"pairingTokens": [{"secret": "abc"}]}}`,
			errContains: `"sync.pairingTokens" is disallowed`,
		},
		{
			name:        "rejects disallowed repo.originInstanceId",
			json:        `{"instance": "prod", "repos": [{"id": "b2", "uri": "/tmp/r", "originInstanceId": "remote-1"}]}`,
			errContains: `"repos[b2].originInstanceId" is disallowed`,
		},
		{
			name:        "rejects disallowed peer initialPairingSecret",
			json:        `{"instance": "prod", "sync": {"knownHosts": [{"instanceId": "srv", "keyId": "k1", "instanceUrl": "https://srv", "initialPairingSecret": "sec"}]}}`,
			errContains: `"sync.knownHosts[k1].initialPairingSecret" is disallowed`,
		},
		{
			name:            "rejects missing instance at reconcile",
			json:            `{"repos": []}`,
			errContains:     "instance ID",
			failAtReconcile: true,
		},
		{
			name:            "rejects unclosed secret expression in hook at reconcile",
			json:            `{"instance": "prod", "repos": [{"id": "r1", "uri": "/tmp/r", "hooks": [{"actionTelegram": {"botToken": "${file:/run/secrets/tg"}}]}]}`,
			errContains:     "unclosed secret reference",
			failAtReconcile: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempJSON(t, tc.json)
			cfg, err := LoadExternalConfig(p)
			if tc.failAtReconcile {
				if err != nil {
					t.Fatalf("LoadExternalConfig() unexpected error before reconcile: %v", err)
				}
				_, _, _, err = ReconcileExternalConfig(nil, cfg, nil)
				if err == nil || !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("ReconcileExternalConfig() error = %v, want substring %q", err, tc.errContains)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("LoadExternalConfig() error = %v, want substring %q", err, tc.errContains)
			}
		})
	}

	t.Run("ValidateConfig rejects unclosed secret expression in standard config", func(t *testing.T) {
		cfg := NewDefaultConfig()
		cfg.Instance = "std-host"
		cfg.Repos = []*v1.Repo{
			{Id: "r1", Uri: "/tmp/r", Password: "${file:/unclosed"},
		}
		err := ValidateConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "unclosed secret reference") {
			t.Fatalf("ValidateConfig() error = %v, want unclosed secret reference", err)
		}
	})
}

func TestLoadIdentityFile(t *testing.T) {
	origKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("loads protojson PrivateKey", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "id.json")
		b, err := protojson.Marshal(origKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LoadIdentityFile(p)
		if err != nil {
			t.Fatalf("LoadIdentityFile() error = %v", err)
		}
		if !proto.Equal(got, origKey) {
			t.Fatalf("got %+v, want %+v", got, origKey)
		}
	})

	t.Run("loads base64 Ed25519 seed (padded and unpadded)", func(t *testing.T) {
		seed, err := base64.RawStdEncoding.DecodeString(origKey.Ed25519Priv)
		if err != nil {
			t.Fatal(err)
		}
		padded := base64.StdEncoding.EncodeToString(seed)
		p := filepath.Join(t.TempDir(), "id.seed")
		if err := os.WriteFile(p, []byte(padded+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LoadIdentityFile(p)
		if err != nil {
			t.Fatalf("LoadIdentityFile() error = %v", err)
		}
		if !proto.Equal(got, origKey) {
			t.Fatalf("got %+v, want %+v", got, origKey)
		}
	})

	t.Run("rejects bad seed length", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "bad.seed")
		if err := os.WriteFile(p, []byte(base64.RawStdEncoding.EncodeToString([]byte("short"))), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadIdentityFile(p); err == nil {
			t.Fatal("expected error for invalid seed size")
		}
	})
}

func TestReconcileExternalConfig(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	overrideID, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	guidA := strings.Repeat("a", 64)
	guidB := strings.Repeat("b", 64)

	existing := &v1.Config{
		Modno:    7,
		Version:  migrations.CurrentVersion,
		Instance: "old-inst",
		Repos: []*v1.Repo{
			{Id: "repo-a", Uri: "/srv/a", Guid: guidA, AutoInitialize: true},
			{Id: "repo-removed", Uri: "/srv/removed", Guid: guidB},
			{Id: "remote-repo", Uri: "/srv/remote", Guid: strings.Repeat("c", 64), OriginInstanceId: "peer-1"},
		},
		Plans: []*v1.Plan{
			{Id: "plan-old", Repo: "repo-removed", Paths: []string{"/tmp"}},
		},
		Multihost: &v1.Multihost{
			Identity: id,
			PairingTokens: []*v1.Multihost_PairingToken{
				{Secret: "stale-secret", Label: "old"},
			},
			KnownHosts: []*v1.Multihost_Peer{
				{InstanceId: "peer-1", Keyid: "k1", InstanceUrl: "https://peer-1", InitialPairingSecret: "old-sec"},
			},
		},
	}

	external := &v1.Config{
		Instance: "new-inst",
		Auth:     &v1.Auth{Disabled: true},
		Repos: []*v1.Repo{
			{Id: "repo-a", Uri: "/srv/a", AutoInitialize: true},
			{Id: "repo-new", Uri: "/srv/new", AutoInitialize: false},
		},
		Plans: []*v1.Plan{
			{Id: "plan-a", Repo: "repo-a", Paths: []string{"/data"}},
		},
	}

	merged, changed, pendingURIs, err := ReconcileExternalConfig(existing, external, nil)
	if err != nil {
		t.Fatalf("ReconcileExternalConfig: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true")
	}
	if len(pendingURIs) != 0 {
		t.Fatalf("expected no pending URI migrations, got %+v", pendingURIs)
	}
	if merged.Modno != 8 || merged.Version != migrations.CurrentVersion {
		t.Fatalf("unexpected modno/version: modno=%d version=%d", merged.Modno, merged.Version)
	}
	if !proto.Equal(merged.GetMultihost().GetIdentity(), id) {
		t.Fatal("expected existing Multihost.Identity to be preserved even when external omits sync")
	}
	if len(merged.GetMultihost().GetPairingTokens()) != 0 {
		t.Fatal("expected pairing tokens to be cleared in external mode")
	}
	if FindRepo(merged, "repo-removed") != nil || FindRepo(merged, "remote-repo") != nil {
		t.Fatal("expected removed and remote repos to be replaced by external repos")
	}
	repoA := FindRepo(merged, "repo-a")
	if repoA == nil || repoA.Guid != guidA || !repoA.AutoInitialize {
		t.Fatalf("expected repo-a guid=%q and AutoInitialize=true preserved, got %+v", guidA, repoA)
	}

	// Second identical reconciliation must be a no-op (changed=false, modno unchanged).
	merged2, changed2, _, err := ReconcileExternalConfig(merged, external, nil)
	if err != nil {
		t.Fatalf("second ReconcileExternalConfig: %v", err)
	}
	if changed2 {
		t.Fatal("expected changed=false on idempotent reconcile")
	}
	if merged2.Modno != merged.Modno {
		t.Fatalf("expected Modno=%d unchanged, got %d", merged.Modno, merged2.Modno)
	}

	// Identity override replaces sync.identity.
	merged3, changed3, _, err := ReconcileExternalConfig(merged2, external, overrideID)
	if err != nil {
		t.Fatalf("override identity reconcile: %v", err)
	}
	if !changed3 || !proto.Equal(merged3.GetMultihost().GetIdentity(), overrideID) {
		t.Fatal("expected identity override to apply and mark changed=true")
	}
}

func TestReconcileExternalConfigURIChangeDeferred(t *testing.T) {
	guidA := strings.Repeat("a", 64)
	existing := NewDefaultConfig()
	existing.Instance = "prod"
	existing.Repos = []*v1.Repo{
		{Id: "repo-a", Uri: "/srv/old", Guid: guidA},
	}

	external := &v1.Config{
		Instance: "prod",
		Auth:     &v1.Auth{Disabled: true},
		Repos: []*v1.Repo{
			{Id: "repo-a", Uri: "/srv/new", Password: "pw", AutoInitialize: true},
		},
	}

	merged, changed, pendingURIs, err := ReconcileExternalConfig(existing, external, nil)
	if err != nil {
		t.Fatalf("ReconcileExternalConfig: %v", err)
	}
	if changed {
		t.Fatalf("expected existing repo to remain unchanged in config until URI verification passes")
	}
	mig, ok := pendingURIs["repo-a"]
	if !ok || mig.ExpectedGUID != guidA || mig.Repo.Uri != "/srv/new" {
		t.Fatalf("unexpected pending URI migration: %+v", pendingURIs)
	}
	if got := FindRepo(merged, "repo-a"); got == nil || got.Uri != "/srv/old" || got.Guid != guidA {
		t.Fatalf("expected merged config to hold old URI/GUID until verified, got %+v", got)
	}
}

func TestConfigManagerSyncExternalConfigAndCompleteURIMigration(t *testing.T) {
	dir := t.TempDir()
	extPath := filepath.Join(dir, "external.json")
	cfgPath := filepath.Join(dir, "config.json")

	if err := os.WriteFile(extPath, []byte(`{
		"instance": "nix-host",
		"repos": [{"id": "local", "uri": "/srv/v1", "autoInitialize": true}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}

	mgr := &ConfigManager{
		Store:              &JsonFileStore{Path: cfgPath},
		ExternalConfigPath: extPath,
	}
	if !mgr.IsExternallyManaged() {
		t.Fatal("expected IsExternallyManaged() = true")
	}
	if err := mgr.SyncExternalConfig(); err != nil {
		t.Fatalf("SyncExternalConfig: %v", err)
	}

	cfg1, err := mgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	identityKeyID := cfg1.GetMultihost().GetIdentity().GetKeyid()
	if identityKeyID == "" {
		t.Fatal("expected generated identity keyid")
	}

	// Simulate orchestrator discovering GUID.
	guid := strings.Repeat("d", 64)
	if err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos[0].Guid = guid
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Idempotent sync keeps GUID and identity intact.
	if err := mgr.SyncExternalConfig(); err != nil {
		t.Fatal(err)
	}
	cfg2, err := mgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Repos[0].Guid != guid || cfg2.GetMultihost().GetIdentity().GetKeyid() != identityKeyID {
		t.Fatalf("expected GUID and identity preserved across sync: %+v", cfg2)
	}

	// Bad external config on reload keeps last-known-good cached config.
	if err := os.WriteFile(extPath, []byte(`{"instance": "nix-host", "unknownField": 123}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SyncExternalConfig(); err == nil {
		t.Fatal("expected error syncing invalid external config")
	}
	cfgAfterBad, err := mgr.Get()
	if err != nil || cfgAfterBad.Instance != "nix-host" {
		t.Fatalf("expected last-known-good config preserved, got cfg=%+v err=%v", cfgAfterBad, err)
	}

	// URI change creates pending migration; CompleteURIMigration applies it.
	if err := os.WriteFile(extPath, []byte(`{
		"instance": "nix-host",
		"repos": [{"id": "local", "uri": "/srv/v2", "autoInitialize": true}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SyncExternalConfig(); err != nil {
		t.Fatal(err)
	}
	migs := mgr.PendingURIMigrations()
	if len(migs) != 1 || migs["local"].ExpectedGUID != guid || migs["local"].Repo.Uri != "/srv/v2" {
		t.Fatalf("unexpected pending migrations: %+v", migs)
	}
	verified := proto.Clone(migs["local"].Repo).(*v1.Repo)
	verified.Guid = guid
	if err := mgr.CompleteURIMigration("local", verified); err != nil {
		t.Fatal(err)
	}
	if len(mgr.PendingURIMigrations()) != 0 {
		t.Fatal("expected pending migrations cleared after CompleteURIMigration")
	}
	cfg3, err := mgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if cfg3.Repos[0].Uri != "/srv/v2" || cfg3.Repos[0].Guid != guid {
		t.Fatalf("expected updated URI and GUID after CompleteURIMigration, got %+v", cfg3.Repos[0])
	}
}

func TestReconcileExternalConfig_DockerRuntimeDefaults(t *testing.T) {
	t.Parallel()

	existing := &v1.Config{
		Modno:    3,
		Version:  migrations.CurrentVersion,
		Instance: "nix-docker",
		Repos: []*v1.Repo{
			{Id: "repo-a", Uri: "/srv/a", Guid: strings.Repeat("a", 64), Password: "pw"},
		},
		Plans: []*v1.Plan{
			{
				Id:    "docker-plan",
				Repo:  "repo-a",
				Paths: []string{"/var/lib/docker/volumes/pgdata/_data", "/var/lib/docker/volumes/override/_data"},
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{
							ContainerName:     "postgres",
							ComposeProject:    "immich",
							ComposeService:    "database",
							AutoSyncMounts:    true,
							CachedDirectPaths: []string{"/var/lib/docker/volumes/pgdata/_data"},
						},
						{
							ContainerName:     "redis",
							ComposeProject:    "immich",
							ComposeService:    "cache",
							AutoSyncMounts:    true,
							CachedDirectPaths: []string{"/var/lib/docker/volumes/redis/_data"},
						},
					},
				},
			},
		},
	}

	// External config declares postgres (omitting runtime-default compose & cached paths)
	// and explicitly overrides redis composeProject and cachedDirectPaths.
	external := &v1.Config{
		Instance: "nix-docker",
		Repos: []*v1.Repo{
			{Id: "repo-a", Uri: "/srv/a", Password: "pw"},
		},
		Plans: []*v1.Plan{
			{
				Id:   "docker-plan",
				Repo: "repo-a",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{
							ContainerName:  "postgres",
							AutoSyncMounts: true,
						},
						{
							ContainerName:     "redis",
							ComposeProject:    "custom-proj",
							AutoSyncMounts:    true,
							CachedDirectPaths: []string{"/custom/redis"},
						},
					},
				},
			},
		},
	}

	merged, changed, _, err := ReconcileExternalConfig(existing, external, nil)
	if err != nil {
		t.Fatalf("ReconcileExternalConfig: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true for updated redis override")
	}

	plan := FindPlan(merged, "docker-plan")
	if plan == nil || plan.GetDocker() == nil || len(plan.GetDocker().GetContainers()) != 2 {
		t.Fatalf("unexpected docker plan: %+v", plan)
	}

	var pgTarget, redisTarget *v1.DockerContainerTarget
	for _, tgt := range plan.Docker.Containers {
		switch tgt.ContainerName {
		case "postgres":
			pgTarget = tgt
		case "redis":
			redisTarget = tgt
		}
	}
	if pgTarget == nil || pgTarget.ComposeProject != "immich" || pgTarget.ComposeService != "database" ||
		len(pgTarget.CachedDirectPaths) != 1 || pgTarget.CachedDirectPaths[0] != "/var/lib/docker/volumes/pgdata/_data" {
		t.Fatalf("expected runtime-default fields preserved on postgres, got %+v", pgTarget)
	}
	if redisTarget == nil || redisTarget.ComposeProject != "custom-proj" || redisTarget.ComposeService != "cache" ||
		len(redisTarget.CachedDirectPaths) != 1 || redisTarget.CachedDirectPaths[0] != "/custom/redis" {
		t.Fatalf("expected external override on redis with compose_service preserved, got %+v", redisTarget)
	}

	wantPaths := []string{"/custom/redis", "/var/lib/docker/volumes/pgdata/_data"}
	if len(plan.Paths) != len(wantPaths) || plan.Paths[0] != wantPaths[0] || plan.Paths[1] != wantPaths[1] {
		t.Fatalf("expected plan.Paths=%v, got %v", wantPaths, plan.Paths)
	}
}

func TestExpandSecrets(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "pw")
	if err := os.WriteFile(pwFile, []byte("from-file$${not-reexpanded}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKREST_TEST_SECRET_URI", "/srv/repo")

	orig := &v1.Repo{
		Id:       "${BACKREST_TEST_SECRET_URI}", // Id does not allow secret expansion
		Uri:      "${BACKREST_TEST_SECRET_URI}",
		Password: "${file:" + pwFile + "}",
		Env:      []string{"FOO=$${BAR}", "PASS=${file:" + pwFile + "}"},
		Flags:    []string{"--repo=${BACKREST_TEST_SECRET_URI}"},
	}

	expanded, err := ExpandSecrets(orig)
	if err != nil {
		t.Fatalf("ExpandSecrets unexpected error: %v", err)
	}
	if expanded.Id != "${BACKREST_TEST_SECRET_URI}" {
		t.Fatalf("Id without allow_secret_expansion should stay untouched, got %q", expanded.Id)
	}
	if expanded.Uri != "/srv/repo" {
		t.Fatalf("Uri = %q, want /srv/repo", expanded.Uri)
	}
	if expanded.Password != "from-file$${not-reexpanded}" {
		t.Fatalf("Password = %q, want single-pass expanded secret", expanded.Password)
	}
	if expanded.Env[0] != "FOO=${BAR}" || expanded.Env[1] != "PASS=from-file$${not-reexpanded}" {
		t.Fatalf("Env = %v, unexpected expansion", expanded.Env)
	}
	if expanded.Flags[0] != "--repo=/srv/repo" {
		t.Fatalf("Flags = %v, unexpected expansion", expanded.Flags)
	}
	if orig.Uri != "${BACKREST_TEST_SECRET_URI}" {
		t.Fatalf("ExpandSecrets mutated input message: %q", orig.Uri)
	}

	if nilRepo, err := ExpandSecrets((*v1.Repo)(nil)); err != nil || nilRepo != nil {
		t.Fatalf("ExpandSecrets(nil) = (%v, %v), want (nil, nil)", nilRepo, err)
	}
}
