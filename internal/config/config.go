package config

import (
	"errors"
	"fmt"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var (
	ErrConfigNotFound   = fmt.Errorf("config not found")
	ErrConfigReadOnly   = errors.New("configuration is managed externally and cannot be modified")
	ErrConfigValidation = errors.New("validation error")
)

type ConfigStore interface {
	Get() (*v1.Config, error)
	Update(config *v1.Config) error
	// Transform atomically reads the current config, passes a deep clone to fn,
	// and if fn returns a non-nil config, saves it. Returning (nil, nil) skips the update.
	Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error
}

// WriteGate is optionally implemented by stores that enforce policy constraints on mutations.
type WriteGate interface {
	CheckWrite(before, after *v1.Config) error
}

// ReadOnlyStore is optionally implemented by stores whose user-editable config is externally managed.
type ReadOnlyStore interface {
	IsReadOnly() bool
}

// ReloadableStore is optionally implemented by stores that reconcile an external config source.
type ReloadableStore interface {
	Reload() (changed bool, err error)
}

// URIMigrationStore is optionally implemented by stores tracking deferred repository URI changes.
type URIMigrationStore interface {
	PendingURIMigrations() map[string]PendingURIMigration
	CompleteURIMigration(repoID string, verifiedRepo *v1.Repo) error
}

// IsReadOnly reports whether store (or a composed inner store) marks user configuration read-only.
func IsReadOnly(store ConfigStore) bool {
	if ro, ok := store.(ReadOnlyStore); ok {
		return ro.IsReadOnly()
	}
	return false
}

// CheckWrite runs store's WriteGate check if supported.
func CheckWrite(store ConfigStore, before, after *v1.Config) error {
	if wg, ok := store.(WriteGate); ok {
		return wg.CheckWrite(before, after)
	}
	return nil
}

type ConfigManager struct {
	Store    ConfigStore
	OnChange eventemitter.EventEmitter[struct{}]

	migrateOnce sync.Once
	migrateErr  error

	cachedMu sync.Mutex
	cached   *v1.Config
}

var (
	_ ConfigStore       = &ConfigManager{}
	_ WriteGate         = &ConfigManager{}
	_ ReadOnlyStore     = &ConfigManager{}
	_ ReloadableStore   = &ConfigManager{}
	_ URIMigrationStore = &ConfigManager{}
)

// IsReadOnly reports whether the underlying store enforces read-only user config.
func (m *ConfigManager) IsReadOnly() bool {
	return m != nil && IsReadOnly(m.Store)
}

// CheckWrite delegates write-policy validation to the underlying store, fetching
// the current cached config if before is nil.
func (m *ConfigManager) CheckWrite(before, after *v1.Config) error {
	if m == nil {
		return nil
	}
	if _, ok := m.Store.(WriteGate); !ok {
		return nil
	}
	if before == nil {
		m.cachedMu.Lock()
		var err error
		before, err = m.getCachedLocked()
		m.cachedMu.Unlock()
		if err != nil {
			return err
		}
	}
	return CheckWrite(m.Store, before, after)
}

// Reload asks the underlying ReloadableStore (if any) to reload and refreshes the cache.
func (m *ConfigManager) Reload() (bool, error) {
	rs, ok := m.Store.(ReloadableStore)
	if !ok {
		return false, nil
	}
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()

	changed, err := rs.Reload()
	if err != nil {
		return false, err
	}
	fresh, err := m.Store.Get()
	if err != nil {
		return false, err
	}
	if err := ValidateConfig(fresh); err != nil {
		return false, fmt.Errorf("%w: %w", ErrConfigValidation, err)
	}
	m.cached = fresh
	if changed {
		m.OnChange.Emit(struct{}{})
	}
	return changed, nil
}

// PendingURIMigrations returns a copy of repository URI changes awaiting GUID verification.
func (m *ConfigManager) PendingURIMigrations() map[string]PendingURIMigration {
	if m == nil {
		return nil
	}
	if um, ok := m.Store.(URIMigrationStore); ok {
		return um.PendingURIMigrations()
	}
	return nil
}

// CompleteURIMigration delegates committing a verified repo URI change to the underlying store.
func (m *ConfigManager) CompleteURIMigration(repoID string, verifiedRepo *v1.Repo) error {
	um, ok := m.Store.(URIMigrationStore)
	if !ok {
		return nil
	}
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()

	prev := m.cached
	if err := um.CompleteURIMigration(repoID, verifiedRepo); err != nil {
		return err
	}
	fresh, err := m.Store.Get()
	if err != nil {
		return err
	}
	m.cached = fresh
	if !proto.Equal(prev, fresh) {
		m.OnChange.Emit(struct{}{})
	}
	return nil
}

func migrateConfig(config *v1.Config, store ConfigStore) error {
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
		if err := ValidateConfig(config); err != nil {
			return fmt.Errorf("validation after migration: %w", err)
		}
		if err := store.Update(config); err != nil {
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

	m.migrateOnce.Do(func() {
		m.migrateErr = migrateConfig(config, m.Store)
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

	config, existed, err := m.loadBaseConfigLocked()
	if err != nil {
		return nil, err
	}
	if !existed {
		m.cached = config
		return m.cached, nil
	}

	if err := ValidateConfig(config); err != nil {
		return nil, err
	}

	m.cached = config
	return config, nil
}

func (m *ConfigManager) Update(config *v1.Config) error {
	m.cachedMu.Lock()
	defer m.cachedMu.Unlock()

	if wg, ok := m.Store.(WriteGate); ok {
		current, err := m.getCachedLocked()
		if err != nil {
			return err
		}
		if err := wg.CheckWrite(current, config); err != nil {
			return err
		}
	}

	if err := ValidateConfig(config); err != nil {
		return fmt.Errorf("%w: %w", ErrConfigValidation, err)
	}

	if err := m.Store.Update(config); err != nil {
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

	if err := CheckWrite(m.Store, current, result); err != nil {
		return err
	}

	if err := ValidateConfig(result); err != nil {
		return fmt.Errorf("%w: %w", ErrConfigValidation, err)
	}

	if err := m.Store.Update(result); err != nil {
		return err
	}
	m.cached = result
	m.OnChange.Emit(struct{}{})
	return nil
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
