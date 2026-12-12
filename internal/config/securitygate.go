package config

import (
	"github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/security"
	"google.golang.org/protobuf/proto"
)

// SecurityPolicyStore wraps a ConfigStore and enforces security.Policy on every
// configuration mutation via WriteGate, Update, and Transform.
type SecurityPolicyStore struct {
	Inner  ConfigStore
	Policy *security.Policy
}

var (
	_ ConfigStore     = &SecurityPolicyStore{}
	_ WriteGate       = &SecurityPolicyStore{}
	_ ReadOnlyStore   = &SecurityPolicyStore{}
	_ ReloadableStore = &SecurityPolicyStore{}
)

// NewSecurityPolicyStore returns inner wrapped with policy enforcement, or inner
// unchanged if policy is nil.
func NewSecurityPolicyStore(inner ConfigStore, policy *security.Policy) ConfigStore {
	if inner == nil || policy == nil {
		return inner
	}
	return &SecurityPolicyStore{
		Inner:  inner,
		Policy: policy,
	}
}

func (s *SecurityPolicyStore) IsReadOnly() bool {
	return IsReadOnly(s.Inner)
}

func (s *SecurityPolicyStore) Get() (*v1.Config, error) {
	return s.Inner.Get()
}

func (s *SecurityPolicyStore) Reload() (bool, error) {
	if rs, ok := s.Inner.(ReloadableStore); ok {
		return rs.Reload()
	}
	return false, nil
}

func (s *SecurityPolicyStore) CheckWrite(before, after *v1.Config) error {
	if err := CheckWrite(s.Inner, before, after); err != nil {
		return err
	}
	return s.Policy.CheckConfigMutation(before, after)
}

func (s *SecurityPolicyStore) Update(next *v1.Config) error {
	before, err := s.Inner.Get()
	if err != nil {
		// Initial config creation (ErrConfigNotFound) treats before as nil so
		// CheckConfigMutation validates every repo and plan in next.
		before = nil
	}
	if err := s.CheckWrite(before, next); err != nil {
		return err
	}
	return s.Inner.Update(next)
}

func (s *SecurityPolicyStore) Transform(fn func(cfg *v1.Config) (*v1.Config, error)) error {
	return s.Inner.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		before := proto.Clone(cfg).(*v1.Config)
		next, err := fn(cfg)
		if err != nil || next == nil {
			return next, err
		}
		if werr := s.CheckWrite(before, next); werr != nil {
			return nil, werr
		}
		return next, nil
	})
}
