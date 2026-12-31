package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"google.golang.org/protobuf/proto"
)

type countingStore struct {
	inner   ConfigStore
	updates int
}

func (c *countingStore) Get() (*v1.Config, error) {
	return c.inner.Get()
}

func (c *countingStore) Update(cfg *v1.Config) error {
	c.updates++
	return c.inner.Update(cfg)
}

func (c *countingStore) Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error {
	return c.inner.Transform(fn)
}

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

	t.Run("valid declarative config with secret refs, pinnable sync.identity, and omitted guid/version/modno", func(t *testing.T) {
		p := writeTempJSON(t, `{
			"instance": "prod-host",
			"auth": {
				"users": [
					{"name": "admin", "passwordBcrypt": "${file:/run/secrets/admin_bcrypt}"}
				]
			},
			"sync": {
				"identity": {
					"ed25519priv": "${file:/run/secrets/identity_seed}"
				}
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
		if _, err := ReconcileExternalConfig(nil, cfg); err != nil {
			t.Fatalf("ReconcileExternalConfig() unexpected error: %v", err)
		}
	})

	t.Run("accepts legacy conditions on non-docker hooks and new triggers with paired actions", func(t *testing.T) {
		p := writeTempJSON(t, `{
			"instance": "prod-host",
			"repos": [
				{
					"id": "r1",
					"uri": "/mnt/backup",
					"password": "pw",
					"hooks": [
						{"triggers": [{"scope": "SCOPE_FLOW"}], "actionCommand": {"command": "mount /mnt", "exitCommand": "umount /mnt"}},
						{"triggers": [{"scope": "SCOPE_FLOW"}], "actionBackgroundCommand": {"command": "rclone serve restic", "readyTimeoutSeconds": 15, "stopTimeoutSeconds": 5}}
					]
				}
			],
			"plans": [
				{
					"id": "hooks-plan",
					"repo": "r1",
					"paths": ["/data"],
					"hooks": [
						{"conditions": ["CONDITION_SNAPSHOT_START"], "actionCommand": {"command": "echo start"}},
						{"conditions": ["CONDITION_SNAPSHOT_START", "CONDITION_SNAPSHOT_SUCCESS"], "actionHealthchecks": {"webhookUrl": "https://hc.example/id"}},
						{"triggers": [{"scope": "SCOPE_TASK_BACKUP"}], "onError": "ON_ERROR_FATAL", "actionDockerLifecycle": {"mode": "MODE_PAUSE_AND_UNPAUSE", "containers": ["/redis"]}}
					]
				}
			]
		}`)

		cfg, err := LoadExternalConfig(p)
		if err != nil {
			t.Fatalf("LoadExternalConfig() unexpected error: %v", err)
		}
		reconciled, err := ReconcileExternalConfig(nil, cfg)
		if err != nil {
			t.Fatalf("ReconcileExternalConfig() unexpected error: %v", err)
		}
		if len(reconciled.Plans[0].Hooks) != 3 {
			t.Fatalf("expected 3 hooks preserved, got %d", len(reconciled.Plans[0].Hooks))
		}
		if h0 := reconciled.Plans[0].Hooks[0]; len(h0.Conditions) != 0 || len(h0.Triggers) != 1 || h0.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(h0.Triggers[0].Edges) != 1 || h0.Triggers[0].Edges[0] != v1.Hook_EDGE_ENTER {
			t.Fatalf("expected legacy conditions normalized to triggers in memory, got %+v", h0)
		}
		if h1 := reconciled.Plans[0].Hooks[1]; len(h1.Conditions) != 0 || len(h1.Triggers) != 1 || h1.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(h1.Triggers[0].Edges) != 0 {
			t.Fatalf("expected single-scope healthchecks conditions collapsed to bracket trigger, got %+v", h1)
		}
		if got := reconciled.Plans[0].Hooks[2].GetActionDockerLifecycle().GetContainers(); len(got) != 1 || got[0] != "redis" {
			t.Fatalf("expected normalized lifecycle docker container [redis], got %v", got)
		}
	})

	t.Run("ExternalConfigStore over v7 sparse config normalizes external legacy conditions in memory", func(t *testing.T) {
		cfgPath := writeTempJSON(t, `{"version": 7, "modno": 1}`)
		extPath := writeTempJSON(t, `{
			"instance": "prod-host",
			"repos": [{"id": "r1", "uri": "/mnt/backup", "guid": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],
			"plans": [{
				"id": "p1",
				"repo": "r1",
				"paths": ["/data"],
				"hooks": [
					{"conditions": ["CONDITION_SNAPSHOT_START"], "actionCommand": {"command": "echo start"}}
				]
			}]
		}`)

		mgr := &ConfigManager{
			Store: NewExternalConfigStore(&JsonFileStore{Path: cfgPath}, extPath),
		}
		got, err := mgr.Get()
		if err != nil {
			t.Fatalf("mgr.Get() unexpected error: %v", err)
		}
		if len(got.Plans[0].Hooks) != 1 || len(got.Plans[0].Hooks[0].Conditions) != 0 || len(got.Plans[0].Hooks[0].Triggers) != 1 {
			t.Fatalf("expected external legacy conditions normalized to triggers, got %+v", got.Plans[0].Hooks)
		}
	})

	tests := []struct {
		name            string
		json            string
		errContains     string
		failAtReconcile bool
	}{
		{
			name:        "rejects unknown JSON fields strictly",
			json:        `{"instance": "prod", "autoInit": true}`,
			errContains: "unknown field",
		},
		{
			name:        "rejects local-state modno",
			json:        `{"instance": "prod", "modno": 5}`,
			errContains: `"modno" is local state`,
		},
		{
			name:        "rejects local-state version",
			json:        `{"instance": "prod", "version": 7}`,
			errContains: `"version" is local state`,
		},
		{
			name:        "rejects local-state externalConfigState",
			json:        `{"instance": "prod", "externalConfigState": {"repoUriHashes": {"r1": "abc"}}}`,
			errContains: `"externalConfigState" is local state`,
		},
		{
			name:        "rejects forbidden sync.pairingTokens",
			json:        `{"instance": "prod", "sync": {"pairingTokens": [{"secret": "abc"}]}}`,
			errContains: `"sync.pairingTokens" is forbidden`,
		},
		{
			name:        "rejects forbidden repo.originInstanceId",
			json:        `{"instance": "prod", "repos": [{"id": "b2", "uri": "/tmp/r", "originInstanceId": "remote-1"}]}`,
			errContains: `"repos[b2].originInstanceId" is forbidden`,
		},
		{
			name:        "rejects forbidden peer initialPairingSecret",
			json:        `{"instance": "prod", "sync": {"knownHosts": [{"instanceId": "srv", "keyId": "k1", "instanceUrl": "https://srv", "initialPairingSecret": "sec"}]}}`,
			errContains: `"sync.knownHosts[k1].initialPairingSecret" is forbidden`,
		},
		{
			name:            "rejects pinned sync.identity missing ed25519priv at reconcile",
			json:            `{"instance": "prod", "sync": {"identity": {"keyId": "` + id.Keyid + `"}}}`,
			errContains:     "identity ed25519priv is required",
			failAtReconcile: true,
		},
		{
			name:            "rejects missing instance at reconcile",
			json:            `{"repos": []}`,
			errContains:     "instance ID",
			failAtReconcile: true,
		},
		{
			name:            "rejects legacy actionDocker at reconcile",
			json:            `{"instance": "prod", "repos": [{"id": "r1", "uri": "/tmp/r", "hooks": [{"conditions": ["CONDITION_SNAPSHOT_START"], "actionDocker": {"action": "ACTION_STOP"}}]}]}`,
			errContains:     "legacy action_docker is no longer supported",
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
				_, err = ReconcileExternalConfig(nil, cfg)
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

func TestReconcileExternalConfigPureOverlayAndPinnable(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pinnedSeed, err := cryptoutil.GeneratePrivateKey()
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

	merged, err := ReconcileExternalConfig(existing, external)
	if err != nil {
		t.Fatalf("ReconcileExternalConfig: %v", err)
	}
	if merged.Version != migrations.CurrentVersion || merged.Modno != 7 {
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

	// Pinning sync.identity in external config replaces existing identity and sparse runtime drops it.
	externalPinned := proto.Clone(external).(*v1.Config)
	externalPinned.Multihost = &v1.Multihost{
		Identity: &v1.PrivateKey{Ed25519Priv: pinnedSeed.Ed25519Priv},
	}
	mergedPinned, err := ReconcileExternalConfig(merged, externalPinned)
	if err != nil {
		t.Fatalf("pinned identity reconcile: %v", err)
	}
	if got := mergedPinned.GetMultihost().GetIdentity().GetEd25519Priv(); got != pinnedSeed.Ed25519Priv {
		t.Fatalf("expected pinned identity seed to win, got %q", got)
	}
	sparse := extractRuntimeState(mergedPinned, externalPinned)
	if sparse.GetMultihost().GetIdentity() != nil {
		t.Fatalf("expected pinned sync.identity omitted from sparse runtime state, got %+v", sparse.GetMultihost().GetIdentity())
	}
	if sparse.GetAuth() != nil || FindRepo(sparse, "repo-a").GetUri() != "" || FindPlan(sparse, "plan-a") != nil {
		t.Fatalf("expected sparse runtime state to exclude declarative fields, got %+v", sparse)
	}
}

func TestReconcileExternalConfigFailFastURIChange(t *testing.T) {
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

	_, err := ReconcileExternalConfig(existing, external)
	if err == nil || !strings.Contains(err.Error(), guidA) || !strings.Contains(err.Error(), "URI changed") {
		t.Fatalf("expected fail-fast URI change error referencing %q, got %v", guidA, err)
	}

	// Pinning the guid explicitly allows the URI change.
	external.Repos[0].Guid = guidA
	merged, err := ReconcileExternalConfig(existing, external)
	if err != nil {
		t.Fatalf("ReconcileExternalConfig with pinned guid: %v", err)
	}
	if got := FindRepo(merged, "repo-a"); got == nil || got.Uri != "/srv/new" || got.Guid != guidA {
		t.Fatalf("expected repo-a migrated with pinned guid, got %+v", got)
	}
}

func TestExternalConfigStorePureOverlayLifecycle(t *testing.T) {
	dir := t.TempDir()
	extPath := filepath.Join(dir, "external.json")
	cfgPath := filepath.Join(dir, "config.json")

	if err := os.WriteFile(extPath, []byte(`{
		"instance": "nix-host",
		"auth": {"users": [{"name": "alice", "passwordBcrypt": "$2a$10$supersecret"}]},
		"repos": [{"id": "local", "uri": "/srv/v1", "password": "top-secret-repo-pw", "autoInitialize": true}],
		"plans": [{"id": "daily", "repo": "local", "paths": ["/etc"]}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}

	fileStore := &JsonFileStore{Path: cfgPath}
	counter := &countingStore{inner: fileStore}
	extStore := NewExternalConfigStore(counter, extPath)
	mgr := &ConfigManager{Store: extStore}

	if !mgr.IsReadOnly() || !IsReadOnly(extStore) {
		t.Fatal("expected IsReadOnly() = true")
	}
	if changed, err := mgr.Reload(); err != nil || !changed {
		t.Fatalf("Reload(): changed=%v err=%v", changed, err)
	}
	if counter.updates != 1 {
		t.Fatalf("expected 1 initial runtime state write, got %d", counter.updates)
	}

	rawBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	rawJSON := string(rawBytes)
	for _, secretStr := range []string{"nix-host", "top-secret-repo-pw", "supersecret", "/srv/v1", "/etc"} {
		if strings.Contains(rawJSON, secretStr) {
			t.Fatalf("sparse config.json leaked declarative value %q:\n%s", secretStr, rawJSON)
		}
	}

	cfg1, err := mgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	identityKeyID := cfg1.GetMultihost().GetIdentity().GetKeyid()
	if identityKeyID == "" {
		t.Fatal("expected generated identity keyid")
	}

	// URI edits while guid == "" are allowed.
	if err := os.WriteFile(extPath, []byte(`{
		"instance": "nix-host",
		"auth": {"users": [{"name": "alice", "passwordBcrypt": "$2a$10$supersecret"}]},
		"repos": [{"id": "local", "uri": "/srv/v1-adjusted", "password": "top-secret-repo-pw", "autoInitialize": true}],
		"plans": [{"id": "daily", "repo": "local", "paths": ["/etc"]}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := mgr.Reload(); err != nil || !changed {
		t.Fatalf("Reload(pre-GUID uri change): changed=%v err=%v", changed, err)
	}
	// Purely declarative SIGHUP must not rewrite config.json.
	if counter.updates != 1 {
		t.Fatalf("expected zero config.json writes on declarative-only reload, got %d", counter.updates)
	}

	// Simulate orchestrator discovering GUID.
	guid := strings.Repeat("d", 64)
	if err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos[0].Guid = guid
		c.Modno++
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}
	if counter.updates != 2 {
		t.Fatalf("expected runtime GUID write to increment updates to 2, got %d", counter.updates)
	}

	// Idempotent reload keeps GUID and identity intact with no disk write.
	if changed, err := mgr.Reload(); err != nil || changed {
		t.Fatalf("Reload(idempotent): changed=%v err=%v", changed, err)
	}
	if counter.updates != 2 {
		t.Fatalf("expected idempotent reload to perform 0 disk writes, got updates=%d", counter.updates)
	}

	// Another declarative edit on SIGHUP updates effective config in memory without touching config.json.
	if err := os.WriteFile(extPath, []byte(`{
		"instance": "nix-host-renamed",
		"auth": {"users": [{"name": "alice", "passwordBcrypt": "$2a$10$supersecret"}]},
		"repos": [{"id": "local", "uri": "/srv/v1-adjusted", "password": "rotated-password", "autoInitialize": true}],
		"plans": [{"id": "daily", "repo": "local", "paths": ["/etc", "/var"]}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := mgr.Reload(); err != nil || !changed {
		t.Fatalf("Reload(declarative): changed=%v err=%v", changed, err)
	}
	if counter.updates != 2 {
		t.Fatalf("expected zero disk writes on declarative reload, got %d", counter.updates)
	}
	cfg2, err := mgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Instance != "nix-host-renamed" || cfg2.Repos[0].Guid != guid || cfg2.GetMultihost().GetIdentity().GetKeyid() != identityKeyID {
		t.Fatalf("expected updated overlay with preserved GUID/identity, got %+v", cfg2)
	}

	// Bad external config on reload keeps last-known-good cached config.
	if err := os.WriteFile(extPath, []byte(`{"instance": "nix-host", "unknownField": 123}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Reload(); err == nil {
		t.Fatal("expected error syncing invalid external config")
	}
	cfgAfterBad, err := mgr.Get()
	if err != nil || cfgAfterBad.Instance != "nix-host-renamed" {
		t.Fatalf("expected last-known-good config preserved, got cfg=%+v err=%v", cfgAfterBad, err)
	}

	// URI change while omitting guid now fails fast and keeps previous config active.
	if err := os.WriteFile(extPath, []byte(`{
		"instance": "nix-host-renamed",
		"auth": {"users": [{"name": "alice", "passwordBcrypt": "$2a$10$supersecret"}]},
		"repos": [{"id": "local", "uri": "/srv/v2", "password": "rotated-password", "autoInitialize": true}],
		"plans": [{"id": "daily", "repo": "local", "paths": ["/etc", "/var"]}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Reload(); err == nil || !strings.Contains(err.Error(), guid) {
		t.Fatalf("expected fail-fast URI change error containing %q, got %v", guid, err)
	}

	// Pinning guid allows the URI change and prunes redundant repo runtime entry from sparse config.json.
	if err := os.WriteFile(extPath, []byte(fmt.Sprintf(`{
		"instance": "nix-host-renamed",
		"auth": {"users": [{"name": "alice", "passwordBcrypt": "$2a$10$supersecret"}]},
		"repos": [{"id": "local", "uri": "/srv/v2", "guid": %q, "password": "rotated-password", "autoInitialize": true}],
		"plans": [{"id": "daily", "repo": "local", "paths": ["/etc", "/var"]}]
	}`, guid)), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := mgr.Reload(); err != nil || !changed {
		t.Fatalf("Reload(uri-change pinned): changed=%v err=%v", changed, err)
	}
	cfg3, err := mgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if cfg3.Repos[0].Uri != "/srv/v2" || cfg3.Repos[0].Guid != guid {
		t.Fatalf("expected updated URI and pinned GUID, got %+v", cfg3.Repos[0])
	}

	// Re-opening config.json without ExternalConfigStore must fail with ErrExternalConfigRequired.
	plainMgr := &ConfigManager{Store: &JsonFileStore{Path: cfgPath}}
	if _, err := plainMgr.Get(); !errors.Is(err, ErrExternalConfigRequired) {
		t.Fatalf("plain ConfigManager.Get() error = %v, want ErrExternalConfigRequired", err)
	}

	// Pinning sync.identity clears generated identity from sparse config.json.
	seed, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	seedFile := filepath.Join(dir, "id.seed")
	if err := os.WriteFile(seedFile, []byte(seed.Ed25519Priv+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extPath, []byte(fmt.Sprintf(`{
		"instance": "nix-host-renamed",
		"sync": {"identity": {"ed25519priv": %q}}
	}`, "${file:"+seedFile+"}")), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := mgr.Reload(); err != nil || !changed {
		t.Fatalf("Reload(pinned identity): changed=%v err=%v", changed, err)
	}
	rawPinnedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawPinnedBytes), seedFile) || strings.Contains(string(rawPinnedBytes), seed.Ed25519Priv) {
		t.Fatalf("sparse config.json leaked pinned identity reference or seed:\n%s", string(rawPinnedBytes))
	}
}

func TestExternalConfigStoreMigratesPreExistingMutableV6Config(t *testing.T) {
	dir := t.TempDir()
	extPath := filepath.Join(dir, "external.json")
	cfgPath := filepath.Join(dir, "config.json")

	key, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	guid := strings.Repeat("a", 64)
	v6Cfg := &v1.Config{
		Version:  6,
		Modno:    4,
		Instance: "mutable-old",
		Repos: []*v1.Repo{
			{Id: "r1", Uri: "/srv/r1", Guid: guid, Password: "old-literal-${PW}"},
		},
		Multihost: &v1.Multihost{Identity: key},
	}
	if err := (&JsonFileStore{Path: cfgPath}).Update(v6Cfg); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(extPath, []byte(`{
		"instance": "ext-new",
		"repos": [{"id": "r1", "uri": "/srv/r1", "password": "${file:/run/secrets/r1-pw}"}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}

	mgr := &ConfigManager{
		Store: NewExternalConfigStore(&JsonFileStore{Path: cfgPath}, extPath),
	}
	cfg, err := mgr.Get()
	if err != nil {
		t.Fatalf("mgr.Get() on migrated v6->external config failed: %v", err)
	}
	if cfg.Version != migrations.CurrentVersion || cfg.Repos[0].Guid != guid || cfg.GetMultihost().GetIdentity().GetKeyid() != key.Keyid {
		t.Fatalf("unexpected migrated external config: %+v", cfg)
	}

	diskBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskBytes), "old-literal") || strings.Contains(string(diskBytes), "/srv/r1") {
		t.Fatalf("expected declarative secrets/URIs stripped from config.json:\n%s", string(diskBytes))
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

	merged, err := ReconcileExternalConfig(existing, external)
	if err != nil {
		t.Fatalf("ReconcileExternalConfig: %v", err)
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

	if len(plan.Paths) != 0 {
		t.Fatalf("expected plan.Paths to remain empty when omitted in external config, got %v", plan.Paths)
	}

	sparse := extractRuntimeState(merged, external)
	sparsePlan := FindPlan(sparse, "docker-plan")
	if sparsePlan == nil || len(sparsePlan.Paths) != 0 {
		t.Fatalf("expected plan.Paths omitted from sparse runtime state, got %+v", sparsePlan)
	}
	// redis had ComposeProject & CachedDirectPaths pinned in external, so sparse retains only unpinned ComposeService.
	var sparseRedis *v1.DockerContainerTarget
	for _, c := range sparsePlan.Docker.Containers {
		if c.ContainerName == "redis" {
			sparseRedis = c
		}
	}
	if sparseRedis == nil || sparseRedis.ComposeProject != "" || len(sparseRedis.CachedDirectPaths) != 0 || sparseRedis.ComposeService != "cache" {
		t.Fatalf("unexpected sparse docker container state for redis: %+v", sparseRedis)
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

	// Unset env vars fail in any secret-expanded field.
	if _, err := ExpandSecrets(&v1.Repo{Password: "p7#x${BACKREST_UNSET_SECRET_VAR}9kL!"}); err == nil {
		t.Fatal("ExpandSecrets expected error for unset env var in Password")
	}
	if _, err := ExpandSecrets(&v1.Repo{Uri: "s3:host/${BACKREST_UNSET_SECRET_VAR}"}); err == nil {
		t.Fatal("ExpandSecrets expected error for unset env var in Uri")
	}
}

func TestExternalConfigStoreWriteGates(t *testing.T) {
	t.Parallel()

	pinnedGUID := strings.Repeat("e", 64)
	extJSON := `{
		"instance": "decl-host",
		"auth": {
			"disabled": false,
			"users": [
				{"name": "alice", "passwordBcrypt": "$2a$10$aaaaaaaaaaaaaaaaaaaaaa"}
			]
		},
		"repos": [
			{"id": "repo-unpinned", "uri": "/srv/unpinned", "autoInitialize": true},
			{"id": "repo-pinned", "uri": "/srv/pinned", "guid": "` + pinnedGUID + `", "autoInitialize": true}
		],
		"plans": [
			{
				"id": "plan-pinned",
				"repo": "repo-pinned",
				"paths": ["/data/fixed"]
			},
			{
				"id": "plan-docker",
				"repo": "repo-unpinned",
				"docker": {
					"containers": [
						{"containerName": "pg", "autoSyncMounts": true},
						{"containerName": "redis", "composeProject": "pinned-proj", "autoSyncMounts": true}
					]
				}
			}
		],
		"sync": {
			"authorizedClients": [
				{"instanceId": "peer-1", "keyId": "k1"}
			]
		}
	}`

	setup := func(t *testing.T) (*ExternalConfigStore, *ConfigManager) {
		t.Helper()
		dir := t.TempDir()
		extPath := filepath.Join(dir, "external.json")
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(extPath, []byte(extJSON), 0600); err != nil {
			t.Fatal(err)
		}
		extStore := NewExternalConfigStore(&JsonFileStore{Path: cfgPath}, extPath)
		mgr := &ConfigManager{Store: extStore}
		if _, err := mgr.Reload(); err != nil {
			t.Fatalf("Reload: %v", err)
		}
		return extStore, mgr
	}

	t.Run("allows unpinned pinnable and modno updates via both ConfigManager and ExternalConfigStore", func(t *testing.T) {
		extStore, mgr := setup(t)
		newGUID := strings.Repeat("f", 64)

		if err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			FindRepo(c, "repo-unpinned").Guid = newGUID
			plan := FindPlan(c, "plan-docker")
			plan.Docker.Containers[0].ComposeProject = "immich"
			plan.Docker.Containers[0].ComposeService = "db"
			plan.Docker.Containers[0].CachedDirectPaths = []string{"/var/lib/docker/volumes/pg/_data"}
			c.Modno++
			return c, nil
		}); err != nil {
			t.Fatalf("allowed Transform failed: %v", err)
		}

		// Also verify direct standalone ExternalConfigStore.Transform allows unpinned runtime updates.
		if err := extStore.Transform(func(c *v1.Config) (*v1.Config, error) {
			FindPlan(c, "plan-docker").Docker.Containers[1].ComposeService = "cache"
			c.Modno++
			return c, nil
		}); err != nil {
			t.Fatalf("direct ExternalConfigStore.Transform failed: %v", err)
		}
	})

	rejectCases := []struct {
		name   string
		mutate func(c *v1.Config)
	}{
		{
			name:   "rejects instance change",
			mutate: func(c *v1.Config) { c.Instance = "other-host" },
		},
		{
			name:   "rejects adding repo",
			mutate: func(c *v1.Config) { c.Repos = append(c.Repos, &v1.Repo{Id: "repo-extra", Uri: "/srv/extra"}) },
		},
		{
			name:   "rejects removing repo",
			mutate: func(c *v1.Config) { c.Repos = c.Repos[:1] },
		},
		{
			name:   "rejects editing repo uri",
			mutate: func(c *v1.Config) { FindRepo(c, "repo-unpinned").Uri = "/srv/changed" },
		},
		{
			name:   "rejects adding plan",
			mutate: func(c *v1.Config) { c.Plans = append(c.Plans, &v1.Plan{Id: "p-extra", Repo: "repo-pinned", Paths: []string{"/x"}}) },
		},
		{
			name:   "rejects editing user password",
			mutate: func(c *v1.Config) { c.Auth.Users[0].Password = &v1.User_PasswordBcrypt{PasswordBcrypt: "new-hash"} },
		},
		{
			name:   "rejects editing authorized clients",
			mutate: func(c *v1.Config) { c.Multihost.AuthorizedClients = nil },
		},
		{
			name: "rejects forbidden pairingTokens",
			mutate: func(c *v1.Config) {
				c.Multihost.PairingTokens = []*v1.Multihost_PairingToken{{Secret: "s"}}
			},
		},
		{
			name:   "rejects pinned repo guid change",
			mutate: func(c *v1.Config) { FindRepo(c, "repo-pinned").Guid = strings.Repeat("1", 64) },
		},
		{
			name:   "rejects pinned plan paths change",
			mutate: func(c *v1.Config) { FindPlan(c, "plan-pinned").Paths = []string{"/other"} },
		},
		{
			name:   "rejects docker plan paths change",
			mutate: func(c *v1.Config) { FindPlan(c, "plan-docker").Paths = []string{"/var/lib/docker/volumes/pg/_data"} },
		},
		{
			name:   "rejects pinned docker composeProject change",
			mutate: func(c *v1.Config) { FindPlan(c, "plan-docker").Docker.Containers[1].ComposeProject = "hijack" },
		},
		{
			name:   "rejects direct externalConfigState mutation",
			mutate: func(c *v1.Config) { c.ExternalConfigState = &v1.ExternalConfigState{RepoUriHashes: map[string]string{"x": "y"}} },
		},
		{name: "rejects direct version mutation", mutate: func(c *v1.Config) { c.Version = 1 }},
		{name: "rejects duplicate identity key", mutate: func(c *v1.Config) { c.Repos[1] = proto.Clone(c.Repos[0]).(*v1.Repo) }},
		{
			name: "rejects replacing identity once initialized",
			mutate: func(c *v1.Config) {
				k2, err := cryptoutil.GeneratePrivateKey()
				if err != nil {
					t.Fatal(err)
				}
				c.Multihost.Identity = k2
			},
		},
		{
			name:   "rejects no-op modno-only bump",
			mutate: func(c *v1.Config) { c.Modno++ },
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			extStore, mgr := setup(t)
			before, err := mgr.Get()
			if err != nil {
				t.Fatal(err)
			}

			// Test via ConfigManager.Transform
			err = mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
				tc.mutate(c)
				return c, nil
			})
			if !errors.Is(err, ErrConfigReadOnly) {
				t.Fatalf("mgr.Transform error = %v, want ErrConfigReadOnly", err)
			}

			// Test via standalone ExternalConfigStore.Update
			candidate := proto.Clone(before).(*v1.Config)
			tc.mutate(candidate)
			if err := extStore.Update(candidate); !errors.Is(err, ErrConfigReadOnly) {
				t.Fatalf("extStore.Update error = %v, want ErrConfigReadOnly", err)
			}

			after, err := mgr.Get()
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(before, after) {
				t.Fatalf("config mutated on rejected write")
			}
		})
	}

	t.Run("allows reordered identity-keyed lists", func(t *testing.T) {
		_, mgr := setup(t)
		newGUID := strings.Repeat("d", 64)
		err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			c.Repos[0], c.Repos[1] = c.Repos[1], c.Repos[0]
			FindRepo(c, "repo-unpinned").Guid = newGUID
			d := FindPlan(c, "plan-docker").Docker
			d.Containers[0], d.Containers[1] = d.Containers[1], d.Containers[0]
			c.Modno++
			return c, nil
		})
		if got, _ := mgr.Get(); err != nil || FindRepo(got, "repo-unpinned").Guid != newGUID {
			t.Fatalf("err=%v guid=%q, want %q", err, FindRepo(got, "repo-unpinned").GetGuid(), newGUID)
		}
	})
}
