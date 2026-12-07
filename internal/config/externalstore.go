package config

import (
	"errors"
	"fmt"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// ExternalConfigStore composes an authoritative external declarative config file
// as a pure read-time overlay over a mutable ConfigStore (e.g. JsonFileStore).
// The mutable store persists only sparse runtime state (version, modno,
// external_config_state, and unpinned pinnable fields such as discovered GUIDs,
// generated multihost identity, and cached Docker paths). Declarative fields and
// secrets from the external file are never written back into the mutable store.
type ExternalConfigStore struct {
	Mutable      ConfigStore
	ExternalPath string

	mu               sync.Mutex
	external         *v1.Config
	effective        *v1.Config
	persistedRuntime *v1.Config
}

var (
	_ ConfigStore     = &ExternalConfigStore{}
	_ WriteGate       = &ExternalConfigStore{}
	_ ReadOnlyStore   = &ExternalConfigStore{}
	_ ReloadableStore = &ExternalConfigStore{}
)

// NewExternalConfigStore constructs a pure-overlay store reconciling externalPath
// over mutable.
func NewExternalConfigStore(mutable ConfigStore, externalPath string) *ExternalConfigStore {
	return &ExternalConfigStore{
		Mutable:      mutable,
		ExternalPath: externalPath,
	}
}

func (s *ExternalConfigStore) IsReadOnly() bool {
	return s != nil && s.ExternalPath != ""
}

func (s *ExternalConfigStore) Get() (*v1.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effective == nil {
		if _, err := s.reloadLocked(); err != nil {
			return nil, err
		}
	}
	return proto.Clone(s.effective).(*v1.Config), nil
}

func (s *ExternalConfigStore) Reload() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadLocked()
}

func (s *ExternalConfigStore) CheckWrite(before, after *v1.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effective == nil {
		if _, err := s.reloadLocked(); err != nil {
			return err
		}
	}
	if before == nil {
		before = s.effective
	}
	return validateExternalWrite(before, after, s.external)
}

func (s *ExternalConfigStore) Update(next *v1.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyWriteLocked(next)
}

func (s *ExternalConfigStore) Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.effective == nil {
		if _, err := s.reloadLocked(); err != nil {
			return err
		}
	}

	cloned := proto.Clone(s.effective).(*v1.Config)
	result, err := fn(cloned)
	if err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	return s.applyWriteLocked(result)
}

func (s *ExternalConfigStore) applyWriteLocked(next *v1.Config) error {
	if s.effective == nil {
		if _, err := s.reloadLocked(); err != nil {
			return err
		}
	}
	if err := validateExternalWrite(s.effective, next, s.external); err != nil {
		return err
	}
	if err := ValidateConfig(next); err != nil {
		return fmt.Errorf("%w: %w", ErrConfigValidation, err)
	}

	updated := proto.Clone(next).(*v1.Config)
	syncRepoURIHashes(updated, s.external)
	sparse := extractRuntimeState(updated, s.external)
	if err := s.Mutable.Update(sparse); err != nil {
		return err
	}

	s.effective = updated
	s.persistedRuntime = proto.Clone(sparse).(*v1.Config)
	next.ExternalConfigState = proto.Clone(updated.ExternalConfigState).(*v1.ExternalConfigState)
	return nil
}

func (s *ExternalConfigStore) loadBaseLocked() (*v1.Config, bool, bool, error) {
	cfg, err := s.Mutable.Get()
	if err != nil {
		if errors.Is(err, ErrConfigNotFound) {
			return NewDefaultConfig(), false, false, nil
		}
		return nil, false, false, err
	}
	if cfg == nil {
		return NewDefaultConfig(), false, false, nil
	}

	migrated := false
	if cfg.Version > 0 && cfg.Version < migrations.CurrentVersion {
		zap.S().Infof("migrating sparse config from version %d to %d", cfg.Version, migrations.CurrentVersion)
		if err := migrations.ApplyMigrations(cfg); err != nil {
			return nil, true, false, err
		}
		migrated = true
	}
	return cfg, true, migrated, nil
}

func (s *ExternalConfigStore) reloadLocked() (bool, error) {
	external, err := LoadExternalConfig(s.ExternalPath)
	if err != nil {
		return false, err
	}

	base, existed, migrated, err := s.loadBaseLocked()
	if err != nil {
		return false, err
	}

	merged, err := ReconcileExternalConfig(base, external)
	if err != nil {
		return false, err
	}

	hadEffective := s.effective != nil
	effectiveChanged := !hadEffective || !configsEqualIgnoringModno(s.effective, merged)
	if hadEffective {
		if effectiveChanged {
			merged.Modno = s.effective.Modno + 1
		} else {
			merged.Modno = s.effective.Modno
		}
	} else if merged.Modno == 0 {
		merged.Modno = 1
	}

	sparse := extractRuntimeState(merged, external)
	runtimeChanged := !existed || migrated || !configsEqualIgnoringModno(base, sparse)
	if runtimeChanged {
		if err := s.Mutable.Update(sparse); err != nil {
			return false, err
		}
	}

	s.external = external
	s.effective = proto.Clone(merged).(*v1.Config)
	s.persistedRuntime = proto.Clone(sparse).(*v1.Config)

	return effectiveChanged, nil
}
