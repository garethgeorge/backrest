package config

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var ErrConfigNotFound = fmt.Errorf("config not found")

type ConfigManager struct {
	Store              ConfigStore
	ExternalConfigPath string
	IdentityFilePath   string
	OnChange           eventemitter.EventEmitter[struct{}]

	migrateOnce sync.Once
	migrateErr  error

	cachedMu    sync.Mutex
	cached      *v1.Config
	pendingURIs map[string]PendingURIMigration
}

var _ ConfigStore = &ConfigManager{}

// IsExternallyManaged reports whether ConfigManager reconciles an authoritative
// external configuration file (disabling UI/API config mutations).
func (m *ConfigManager) IsExternallyManaged() bool {
	return m != nil && m.ExternalConfigPath != ""
}

// PendingURIMigrations returns a copy of repository URI changes awaiting GUID
// verification before being committed to config.json.
func (m *ConfigManager) PendingURIMigrations() map[string]PendingURIMigration {
	if m == nil {
		return nil
	}
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()
	if len(m.pendingURIs) == 0 {
		return nil
	}
	out := make(map[string]PendingURIMigration, len(m.pendingURIs))
	for k, v := range m.pendingURIs {
		out[k] = PendingURIMigration{
			Repo:         proto.Clone(v.Repo).(*v1.Repo),
			ExpectedGUID: v.ExpectedGUID,
		}
	}
	return out
}

// SyncExternalConfig loads ExternalConfigPath (and optional IdentityFilePath),
// reconciles it with Store's config.json, writes updates when changed, and emits
// OnChange if the active config or pending URI migrations changed.
func (m *ConfigManager) SyncExternalConfig() error {
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()
	return m.syncExternalConfigLocked(true)
}

func (m *ConfigManager) syncExternalConfigLocked(emitOnChange bool) error {
	if m.ExternalConfigPath == "" {
		return nil
	}

	external, err := LoadExternalConfig(m.ExternalConfigPath)
	if err != nil {
		return err
	}

	var identityOverride *v1.PrivateKey
	if m.IdentityFilePath != "" {
		identityOverride, err = LoadIdentityFile(m.IdentityFilePath)
		if err != nil {
			return err
		}
	}

	base, existed, err := m.loadBaseConfigLocked()
	if err != nil {
		return err
	}

	merged, changed, newPending, err := ReconcileExternalConfig(base, external, identityOverride)
	if err != nil {
		return err
	}

	if changed || !existed {
		if err := m.Store.Update(merged); err != nil {
			return err
		}
	}

	pendingChanged := !pendingURIMapsEqual(m.pendingURIs, newPending)
	hadCached := m.cached != nil
	m.cached = merged
	m.pendingURIs = newPending

	if emitOnChange && (!hadCached || changed || pendingChanged) {
		m.OnChange.Emit(struct{}{})
	}
	return nil
}

// CompleteURIMigration commits a verified repo URI change to config.json and
// clears its pending migration entry if it still matches the active migration.
func (m *ConfigManager) CompleteURIMigration(repoID string, verifiedRepo *v1.Repo) error {
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()

	mig, ok := m.pendingURIs[repoID]
	if !ok || verifiedRepo == nil || mig.Repo.GetUri() != verifiedRepo.GetUri() {
		return nil
	}

	current, err := m.getCachedLocked()
	if err != nil {
		return err
	}

	cloned := proto.Clone(current).(*v1.Config)
	idx := slices.IndexFunc(cloned.Repos, func(r *v1.Repo) bool { return r.Id == repoID })
	if idx == -1 {
		delete(m.pendingURIs, repoID)
		return nil
	}

	cloned.Repos[idx] = proto.Clone(verifiedRepo).(*v1.Repo)
	if err := ValidateConfig(cloned); err != nil {
		return err
	}

	cloned.Modno++
	if err := m.Store.Update(cloned); err != nil {
		return err
	}

	delete(m.pendingURIs, repoID)
	m.cached = cloned
	m.OnChange.Emit(struct{}{})
	return nil
}

func (m *ConfigManager) migrate(config *v1.Config) error {
	// Check if we need to migrate
	mutated, err := PopulateRequiredFields(config)
	if err != nil {
		return fmt.Errorf("populate required fields: %w", err)
	}
	if config.Version < migrations.CurrentVersion {
		zap.S().Infof("migrating config from version %d to %d", config.Version, migrations.CurrentVersion)
		if err := migrations.ApplyMigrations(config); err != nil {
			return err
		}
		// Migrations may clear required fields (e.g. legacy identities); re-populate.
		if _, err := PopulateRequiredFields(config); err != nil {
			return fmt.Errorf("populate required fields after migration: %w", err)
		}
		mutated = true
	}
	if mutated {
		// Check validations
		if err := ValidateConfig(config); err != nil {
			return fmt.Errorf("validation after migration: %v", err)
		}

		// Write back the migrated config.
		if err := m.Store.Update(config); err != nil {
			return err
		}
	}
	return nil
}

func (m *ConfigManager) Get() (*v1.Config, error) {
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()
	return m.getCachedLocked()
}

func (m *ConfigManager) loadBaseConfigLocked() (config *v1.Config, existed bool, err error) {
	config, err = m.Store.Get()
	if err != nil {
		if errors.Is(err, ErrConfigNotFound) {
			return NewDefaultConfig(), false, nil
		}
		return nil, false, err
	}
	if config == nil {
		return NewDefaultConfig(), false, nil
	}

	// Try to apply migrations
	m.migrateOnce.Do(func() {
		m.migrateErr = m.migrate(config)
	})
	if m.migrateErr != nil {
		return nil, true, m.migrateErr
	}
	return config, true, nil
}

// getCachedLocked returns the cached config, loading from the store if necessary.
// Must be called with cachedMu held.
func (m *ConfigManager) getCachedLocked() (*v1.Config, error) {
	if m.cached != nil {
		return m.cached, nil
	}

	if m.ExternalConfigPath != "" {
		if err := m.syncExternalConfigLocked(false); err != nil {
			return nil, err
		}
		return m.cached, nil
	}

	config, existed, err := m.loadBaseConfigLocked()
	if err != nil {
		return nil, err
	}
	if !existed {
		m.cached = config
		return m.cached, nil
	}

	// Validate the config
	if err := ValidateConfig(config); err != nil {
		return nil, err
	}

	// Finally cache it for performance
	m.cached = config

	return config, nil
}

func (m *ConfigManager) Update(config *v1.Config) error {
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()

	if err := ValidateConfig(config); err != nil {
		return err
	}

	err := m.Store.Update(config)
	if err != nil {
		return err
	}
	m.cached = config
	m.OnChange.Emit(struct{}{})
	return nil
}

// Transform atomically reads the current config, passes a deep clone to fn,
// and saves the result. If fn returns a nil config, no update is performed.
// The caller should not call Get/Update on the ConfigManager from within fn.
func (m *ConfigManager) Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error {
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()

	current, err := m.getCachedLocked()
	if err != nil {
		return err
	}

	cloned := proto.Clone(current).(*v1.Config)
	result, err := fn(cloned)
	if err != nil {
		return err
	}
	if result == nil {
		return nil // no update requested
	}

	if err := ValidateConfig(result); err != nil {
		return err
	}

	if err := m.Store.Update(result); err != nil {
		return err
	}
	m.cached = result
	m.OnChange.Emit(struct{}{})
	return nil
}

type ConfigStore interface {
	Get() (*v1.Config, error)
	Update(config *v1.Config) error
	// Transform atomically reads the current config, passes a deep clone to fn,
	// and if fn returns a non-nil config, saves it. Returning (nil, nil) skips the update.
	Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error
}

func NewDefaultConfig() *v1.Config {
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "",
		Repos:    []*v1.Repo{},
		Plans:    []*v1.Plan{},
		Auth: &v1.Auth{
			Disabled: true,
		},
	}
	_, err := PopulateRequiredFields(cfg)
	if err != nil {
		zap.S().Fatalf("failed to populate required fields in default config: %v", err)
	}
	return cfg
}

func PopulateRequiredFields(config *v1.Config) (mutated bool, err error) {
	if config.GetMultihost() == nil {
		config.Multihost = &v1.Multihost{}
		mutated = true
	}
	if config.GetMultihost().Identity == nil {
		identity, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			return false, fmt.Errorf("generate private key: %w", err)
		}
		config.GetMultihost().Identity = identity
		mutated = true
	}
	return
}
