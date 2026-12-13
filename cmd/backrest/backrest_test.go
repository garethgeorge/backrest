package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/security"
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
)

func testOperation(msg string) *v1.Operation {
	return &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          "test-repo",
		RepoGuid:        "test-repo-guid",
		PlanId:          "test-plan",
		UnixTimeStartMs: 1_000,
		UnixTimeEndMs:   2_000,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		DisplayMessage:  msg,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
}

func queryAllOpMessages(t *testing.T, log *oplog.OpLog) []string {
	t.Helper()
	var msgs []string
	if err := log.Query(oplog.Query{}, func(op *v1.Operation) error {
		msgs = append(msgs, op.DisplayMessage)
		return nil
	}); err != nil {
		t.Fatalf("query oplog: %v", err)
	}
	return msgs
}

func TestOpenOpLog_MigrationCorruptError_RestoresValidBackup(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	// Step 1: Create initial valid DB with op1 and take a clean backup b1.
	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("initial openOpLog: %v", err)
	}
	if err := log1.Add(testOperation("op1")); err != nil {
		t.Fatalf("add op1: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	b1Path := fmt.Sprintf("%s-%s-s%02dm%02d.backup",
		oplogFile, time.Now().Add(time.Second).Format("20060102.150405.000"), 6, oplog.CurrentVersion)
	rawClean, err := os.ReadFile(oplogFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b1Path, rawClean, 0600); err != nil {
		t.Fatal(err)
	}

	// Step 2: Add op2 to main DB so migration detects SQLITE_CORRUPT on main DB only.
	log2, store2, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("second openOpLog: %v", err)
	}
	if err := log2.Add(testOperation("op2")); err != nil {
		t.Fatalf("add op2: %v", err)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("close store2: %v", err)
	}

	applyWithCorrupt := func(log *oplog.OpLog) error {
		var hasOp2 bool
		if err := log.Query(oplog.Query{}, func(op *v1.Operation) error {
			if op.DisplayMessage == "op2" {
				hasOp2 = true
			}
			return nil
		}); err != nil {
			return err
		}
		if hasOp2 {
			return fmt.Errorf("apply migration: %w", sqlite3.CORRUPT)
		}
		return oplog.ApplyMigrations(log)
	}

	// Step 3: openOpLog quarantines main DB on SQLITE_CORRUPT and restores b1.
	recoveredLog, recoveredStore, err := openOpLog(oplogFile, cfg, applyWithCorrupt)
	if err != nil {
		t.Fatalf("expected recovery after SQLITE_CORRUPT migration failure, got error: %v", err)
	}
	defer recoveredStore.Close()

	msgs := queryAllOpMessages(t, recoveredLog)
	if len(msgs) != 1 || msgs[0] != "op1" {
		t.Fatalf("expected [op1] restored from backup, got %v", msgs)
	}

	if q, _ := filepath.Glob(oplogFile + ".corrupt.*"); len(q) != 1 {
		t.Fatalf("expected corrupt oplogFile to be quarantined, got %v", q)
	}
}

func TestOpenOpLog_MigrationIOError_FailsFastWithoutWipingDB(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := log1.Add(testOperation("healthy-op")); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	backups, _ := filepath.Glob(oplogFile + "-*.backup")
	for _, b := range backups {
		_ = os.Remove(b)
	}

	// Simulate transient disk I/O error during migration; must NOT quarantine or wipe DB.
	applyWithIOErr := func(log *oplog.OpLog) error {
		return fmt.Errorf("couldn't apply migration 5: transform: rows err: %w", sqlite3.IOERR)
	}

	_, _, err = openOpLog(oplogFile, cfg, applyWithIOErr)
	if !errors.Is(err, sqlite3.IOERR) {
		t.Fatalf("expected sqlite3.IOERR error, got %v", err)
	}
	if !strings.Contains(err.Error(), "database left untouched") {
		t.Fatalf("expected actionable fail-fast message, got: %v", err)
	}
	if q, _ := filepath.Glob(oplogFile + ".corrupt.*"); len(q) != 0 {
		t.Fatalf("IOERR must not quarantine DB, got %v", q)
	}

	reopenedLog, reopenedStore, err := openOpLog(oplogFile, cfg, nil)
	if err != nil {
		t.Fatalf("reopen after IOERR failed: %v", err)
	}
	defer reopenedStore.Close()
	if msgs := queryAllOpMessages(t, reopenedLog); len(msgs) != 1 || msgs[0] != "healthy-op" {
		t.Fatalf("expected healthy-op preserved after IOERR, got %v", msgs)
	}
}

func TestOpenOpLog_DowngradeError_DoesNotWipeDB(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := log1.Add(testOperation("future-op")); err != nil {
		t.Fatal(err)
	}
	if err := store1.SetVersion(oplog.CurrentVersion + 10); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	_, _, err = openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err == nil {
		t.Fatal("expected error for newer oplog spec version")
	}
	if sqlitestore.IsCorruptionError(err) {
		t.Fatalf("downgrade error must not be classified as corruption: %v", err)
	}
	if q, _ := filepath.Glob(filepath.Join(dir, "*.corrupt.*")); len(q) != 0 {
		t.Fatalf("downgrade error must not quarantine DB, got %v", q)
	}

	// Ensure lock was released and DB can still be opened without migration check.
	_, store2, err := openOpLog(oplogFile, cfg, nil)
	if err != nil {
		t.Fatalf("reopen without migrations: %v", err)
	}
	defer store2.Close()
}

func TestOpenOpLog_CorruptHeaderAndShm_RestoresBackup(t *testing.T) {
	dir := t.TempDir()
	oplogFile := filepath.Join(dir, "oplog.sqlite")
	cfg := &v1.Config{}

	log1, store1, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := log1.Add(testOperation("restored-op")); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// Replace empty initial backup with one containing restored-op.
	oldBackups, _ := filepath.Glob(oplogFile + "-*.backup")
	for _, b := range oldBackups {
		_ = os.Remove(b)
	}
	bPath := fmt.Sprintf("%s-%s-s%02dm%02d.backup",
		oplogFile, time.Now().Format("20060102.150405.000"), 6, oplog.CurrentVersion)
	rawClean, err := os.ReadFile(oplogFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, rawClean, 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate -shm renamed to oplog.sqlite.
	shmHeader := make([]byte, 32768)
	copy(shmHeader, []byte{0x18, 0x09, 0x22, 0x00, 0x01, 0x00, 0x00, 0x00})
	if err := os.WriteFile(oplogFile, shmHeader, 0600); err != nil {
		t.Fatal(err)
	}

	recoveredLog, recoveredStore, err := openOpLog(oplogFile, cfg, oplog.ApplyMigrations)
	if err != nil {
		t.Fatalf("expected recovery from corrupt header, got: %v", err)
	}
	defer recoveredStore.Close()

	msgs := queryAllOpMessages(t, recoveredLog)
	if len(msgs) != 1 || msgs[0] != "restored-op" {
		t.Fatalf("expected [restored-op], got %v", msgs)
	}
	if q, _ := filepath.Glob(oplogFile + ".corrupt.*"); len(q) != 1 {
		t.Fatalf("expected 1 quarantined file, got %v", q)
	}
}

func TestValidateConfigOfflineAndAppConfigManager(t *testing.T) {
	t.Run("validates external config with secret-referenced identity offline", func(t *testing.T) {
		dir := t.TempDir()
		extPath := filepath.Join(dir, "external.json")
		missingSeedPath := filepath.Join(dir, "nonexistent-seed")

		extBody := fmt.Sprintf(
			`{"instance":"nix-box","repos":[{"id":"r1","uri":"/srv/r1","autoInitialize":true}],"sync":{"identity":{"ed25519priv":%q}}}`,
			"${file:"+missingSeedPath+"}",
		)
		if err := os.WriteFile(extPath, []byte(extBody), 0600); err != nil {
			t.Fatal(err)
		}

		t.Setenv(env.EnvVarExternalConfigPath, extPath)
		t.Setenv(env.EnvVarConfigPath, filepath.Join(dir, "config.json"))

		if err := validateConfigOffline(); err != nil {
			t.Fatalf("validateConfigOffline(valid) unexpected error: %v", err)
		}
		// Must not touch config.json during validation.
		if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
			t.Fatalf("validateConfigOffline created config.json unexpectedly: %v", err)
		}

		if err := os.WriteFile(extPath, []byte(`{"instance":"nix-box","unknownField":true}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := validateConfigOffline(); err == nil {
			t.Fatal("expected validateConfigOffline to fail on unknown field")
		}
	})

	t.Run("validates standard config offline without mutating file and rejects external-mode config without flag", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		raw := `{"version":7,"instance":"std-box","auth":{"disabled":true}}`
		if err := os.WriteFile(cfgPath, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}

		t.Setenv(env.EnvVarExternalConfigPath, "")
		t.Setenv(env.EnvVarConfigPath, cfgPath)

		if err := validateConfigOffline(); err != nil {
			t.Fatalf("validateConfigOffline(standard) error: %v", err)
		}
		got, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != raw {
			t.Fatalf("validateConfigOffline mutated standard config file")
		}

		extModeSparse := `{"modno":1,"version":7,"externalConfigState":{}}`
		if err := os.WriteFile(cfgPath, []byte(extModeSparse), 0600); err != nil {
			t.Fatal(err)
		}
		if err := validateConfigOffline(); !errors.Is(err, config.ErrExternalConfigRequired) {
			t.Fatalf("validateConfigOffline(ext-state without flag) error = %v, want ErrExternalConfigRequired", err)
		}
	})

	t.Run("newAppConfigManager overlays external config, keeps config.json sparse, and blocks disabling external mode", func(t *testing.T) {
		dir := t.TempDir()
		extPath := filepath.Join(dir, "external.json")
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(extPath, []byte(`{"instance":"app-1"}`), 0600); err != nil {
			t.Fatal(err)
		}

		t.Setenv(env.EnvVarExternalConfigPath, extPath)
		t.Setenv(env.EnvVarConfigPath, cfgPath)

		mgr, err := newAppConfigManager()
		if err != nil {
			t.Fatalf("newAppConfigManager: %v", err)
		}
		cfg, err := mgr.Get()
		if err != nil || cfg.Instance != "app-1" {
			t.Fatalf("Get() = %+v, err=%v", cfg, err)
		}

		// Reload valid update.
		if err := os.WriteFile(extPath, []byte(`{"instance":"app-2"}`), 0600); err != nil {
			t.Fatal(err)
		}
		changed, err := mgr.Reload()
		if err != nil || !changed {
			t.Fatalf("Reload(): changed=%v err=%v", changed, err)
		}
		if got, _ := mgr.Get(); got.Instance != "app-2" {
			t.Fatalf("expected updated instance app-2, got %+v", got)
		}

		// Persisted config.json stays sparse (runtime state + externalConfigState only, no declarative instance).
		diskCfg, err := (&config.JsonFileStore{Path: cfgPath}).Get()
		if err != nil {
			t.Fatalf("read disk config.json: %v", err)
		}
		if diskCfg.Instance != "" || diskCfg.GetExternalConfigState() == nil {
			t.Fatalf("expected sparse runtime-only disk config without declarative instance, got %+v", diskCfg)
		}

		// Restarting without BACKREST_EXTERNAL_CONFIG against an external-mode config.json must fail.
		t.Setenv(env.EnvVarExternalConfigPath, "")
		if _, err := newAppConfigManager(); !errors.Is(err, config.ErrExternalConfigRequired) {
			t.Fatalf("newAppConfigManager without external config error = %v, want ErrExternalConfigRequired", err)
		}
	})
}

func TestSecurityPolicyStoreAndHardenedHint(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	userData := filepath.Join(dir, "userdata")
	if err := os.MkdirAll(userData, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"version":7,"instance":"std-box","auth":{"disabled":true}}`), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(env.EnvVarExternalConfigPath, "")
	t.Setenv(env.EnvVarConfigPath, cfgPath)
	t.Setenv(env.EnvVarDataDir, filepath.Join(dir, "data"))
	t.Setenv(env.EnvVarSecurityProfile, "")
	t.Setenv(env.EnvVarSecurityAllow, "")
	t.Setenv(env.EnvVarSecurityDeny, "")

	pol, err := security.NewPolicy(security.Config{
		Profile:      "hardened",
		AllowedPaths: []string{userData},
		DetectMounts: func() (bool, []security.MountRoot, error) { return false, nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	mgr, err := newAppConfigManagerWithSecurity(pol)
	if err != nil {
		t.Fatalf("newAppConfigManagerWithSecurity: %v", err)
	}
	if err := mgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos = append(c.Repos, &v1.Repo{
			Id:       "bad-sftp",
			Guid:     strings.Repeat("a", 64),
			Uri:      "sftp:user@host:/repo",
			Password: "pw",
		})
		return c, nil
	}); !errors.Is(err, security.ErrPolicyViolation) {
		t.Fatalf("expected ErrPolicyViolation writing sftp repo through secured ConfigManager, got %v", err)
	}

	compatCfg := &v1.Config{
		Instance: "hint-box",
		Repos: []*v1.Repo{
			{Id: "s3", Uri: "s3:https://s3.example.com/b", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "p1", Repo: "s3", Paths: []string{userData}},
		},
	}
	if !maybeHintHardenedProfile(compatCfg, []string{filepath.Join(dir, "data")}) {
		t.Fatal("expected compatible config to trigger hardened hint when profile is unset")
	}

	incompatCfg := &v1.Config{
		Instance: "nohint-box",
		Repos: []*v1.Repo{
			{Id: "sftp", Uri: "sftp:user@host:/repo"},
		},
	}
	if maybeHintHardenedProfile(incompatCfg, []string{filepath.Join(dir, "data")}) {
		t.Fatal("expected sftp config not to trigger hardened hint")
	}
}
