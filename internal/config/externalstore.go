package config

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"google.golang.org/protobuf/proto"
)

// ExternalConfigStore composes an authoritative external declarative config file
// (and optional identity file) over a mutable ConfigStore (e.g. JsonFileStore).
// Reads return the reconciled view, Reload() refreshes from disk, and writes
// through Update/Transform/CheckWrite only permit runtime-owned and unpinned
// runtime-default fields to change.
type ExternalConfigStore struct {
	Mutable      ConfigStore
	ExternalPath string
	IdentityPath string

	mu               sync.Mutex
	migrateOnce      sync.Once
	migrateErr       error
	external         *v1.Config
	identityOverride *v1.PrivateKey
	effective        *v1.Config
	pendingURIs      map[string]PendingURIMigration
}

var (
	_ ConfigStore       = &ExternalConfigStore{}
	_ WriteGate         = &ExternalConfigStore{}
	_ ReadOnlyStore     = &ExternalConfigStore{}
	_ ReloadableStore   = &ExternalConfigStore{}
	_ URIMigrationStore = &ExternalConfigStore{}
)

// NewExternalConfigStore constructs a composed store reconciling externalPath
// (and optional identityPath) over mutable.
func NewExternalConfigStore(mutable ConfigStore, externalPath, identityPath string) *ExternalConfigStore {
	return &ExternalConfigStore{
		Mutable:      mutable,
		ExternalPath: externalPath,
		IdentityPath: identityPath,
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
	return validateExternalWrite(before, after, s.external, s.identityOverride)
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

func (s *ExternalConfigStore) PendingURIMigrations() map[string]PendingURIMigration {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pendingURIs) == 0 {
		return nil
	}
	out := make(map[string]PendingURIMigration, len(s.pendingURIs))
	for k, v := range s.pendingURIs {
		out[k] = PendingURIMigration{
			Repo:         proto.Clone(v.Repo).(*v1.Repo),
			ExpectedGUID: v.ExpectedGUID,
		}
	}
	return out
}

func (s *ExternalConfigStore) CompleteURIMigration(repoID string, verifiedRepo *v1.Repo) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	mig, ok := s.pendingURIs[repoID]
	if !ok || verifiedRepo == nil || mig.Repo.GetUri() != verifiedRepo.GetUri() {
		return nil
	}
	if s.effective == nil {
		if _, err := s.reloadLocked(); err != nil {
			return err
		}
	}

	cloned := proto.Clone(s.effective).(*v1.Config)
	idx := slices.IndexFunc(cloned.Repos, func(r *v1.Repo) bool { return r.Id == repoID })
	if idx == -1 {
		delete(s.pendingURIs, repoID)
		return nil
	}

	cloned.Repos[idx] = proto.Clone(verifiedRepo).(*v1.Repo)
	if err := ValidateConfig(cloned); err != nil {
		return fmt.Errorf("%w: %w", ErrConfigValidation, err)
	}

	cloned.Modno++
	if err := s.Mutable.Update(cloned); err != nil {
		return err
	}

	delete(s.pendingURIs, repoID)
	s.effective = proto.Clone(cloned).(*v1.Config)
	return nil
}

func (s *ExternalConfigStore) applyWriteLocked(next *v1.Config) error {
	if s.effective == nil {
		if _, err := s.reloadLocked(); err != nil {
			return err
		}
	}
	if err := validateExternalWrite(s.effective, next, s.external, s.identityOverride); err != nil {
		return err
	}
	if err := ValidateConfig(next); err != nil {
		return fmt.Errorf("%w: %w", ErrConfigValidation, err)
	}
	if err := s.Mutable.Update(next); err != nil {
		return err
	}
	s.effective = proto.Clone(next).(*v1.Config)
	return nil
}

func (s *ExternalConfigStore) loadBaseLocked() (*v1.Config, bool, error) {
	cfg, err := s.Mutable.Get()
	if err != nil {
		if errors.Is(err, ErrConfigNotFound) {
			return NewDefaultConfig(), false, nil
		}
		return nil, false, err
	}
	if cfg == nil {
		return NewDefaultConfig(), false, nil
	}

	s.migrateOnce.Do(func() {
		s.migrateErr = migrateConfig(cfg, s.Mutable)
	})
	if s.migrateErr != nil {
		return nil, true, s.migrateErr
	}
	return cfg, true, nil
}

func (s *ExternalConfigStore) reloadLocked() (bool, error) {
	external, err := LoadExternalConfig(s.ExternalPath)
	if err != nil {
		return false, err
	}

	var identityOverride *v1.PrivateKey
	if s.IdentityPath != "" {
		identityOverride, err = LoadIdentityFile(s.IdentityPath)
		if err != nil {
			return false, err
		}
	}

	base, existed, err := s.loadBaseLocked()
	if err != nil {
		return false, err
	}

	merged, changed, newPending, err := ReconcileExternalConfig(base, external, identityOverride)
	if err != nil {
		return false, err
	}

	if changed || !existed {
		if err := s.Mutable.Update(merged); err != nil {
			return false, err
		}
	}

	pendingChanged := !pendingURIMapsEqual(s.pendingURIs, newPending)
	hadEffective := s.effective != nil
	s.external = external
	s.identityOverride = identityOverride
	s.effective = proto.Clone(merged).(*v1.Config)
	s.pendingURIs = newPending

	return !hadEffective || changed || pendingChanged, nil
}
