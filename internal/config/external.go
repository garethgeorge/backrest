package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/hashicorp/go-multierror"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const maxIdentityFileBytes = 64 * 1024

// PendingURIMigration represents a repository whose URI changed in external config
// without pinning a new GUID. Backrest keeps the previous repo entry in config.json
// until the orchestrator confirms the repository at the new URI shares ExpectedGUID.
type PendingURIMigration struct {
	Repo         *v1.Repo
	ExpectedGUID string
}

// LoadIdentityFile loads a multihost Ed25519 private key from either a protojson
// PrivateKey object or a base64-encoded 32-byte Ed25519 seed.
func LoadIdentityFile(path string) (*v1.PrivateKey, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open identity file %q: %w", path, err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxIdentityFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read identity file %q: %w", path, err)
	}
	if len(data) > maxIdentityFileBytes {
		return nil, fmt.Errorf("identity file %q exceeds maximum size of %d bytes", path, maxIdentityFileBytes)
	}

	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, fmt.Errorf("identity file %q is empty", path)
	}

	if strings.HasPrefix(trimmed, "{") {
		var key v1.PrivateKey
		if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal([]byte(trimmed), &key); err != nil {
			return nil, fmt.Errorf("parse JSON identity file %q: %w", path, err)
		}
		if _, err := cryptoutil.NewPrivateKey(&key); err != nil {
			return nil, fmt.Errorf("verify identity file %q: %w", path, err)
		}
		return &key, nil
	}

	seed, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(trimmed, "="))
	if err != nil {
		return nil, fmt.Errorf("decode base64 Ed25519 seed in identity file %q: %w", path, err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("identity file %q: expected %d-byte Ed25519 seed, got %d bytes", path, ed25519.SeedSize, len(seed))
	}
	key, err := cryptoutil.PrivateKeyFromSeed(seed)
	if err != nil {
		return nil, fmt.Errorf("build key from identity file %q: %w", path, err)
	}
	if _, err := cryptoutil.NewPrivateKey(key); err != nil {
		return nil, fmt.Errorf("verify identity file %q: %w", path, err)
	}
	return key, nil
}

// LoadExternalConfig reads, strictly parses, and validates external-config field
// mode policies on an external declarative configuration JSON file.
func LoadExternalConfig(path string) (*v1.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read external config %q: %w", path, err)
	}

	var cfg v1.Config
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse external config %q: %w", path, err)
	}

	var fieldErr error
	validateExternalFieldModes(cfg.ProtoReflect(), "", &fieldErr)
	if fieldErr != nil {
		return nil, fmt.Errorf("validate external config %q: %w", path, fieldErr)
	}
	return &cfg, nil
}

func validateExternalFieldModes(msg protoreflect.Message, path string, errs *error) {
	msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		fieldPath := joinFieldPath(path, fd.JSONName())
		switch getFieldMeta(fd).GetExternalConfig() {
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_RUNTIME_OWNED:
			*errs = multierror.Append(*errs, fmt.Errorf("field %q is runtime-owned and cannot be set in external config", fieldPath))
			return true
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_DISALLOWED:
			*errs = multierror.Append(*errs, fmt.Errorf("field %q is disallowed in external config mode", fieldPath))
			return true
		}

		if fd.IsMap() || fd.Message() == nil {
			return true
		}

		if fd.IsList() {
			list := v.List()
			idField := findIdentityKeyField(fd.Message())
			for i := 0; i < list.Len(); i++ {
				elem := list.Get(i).Message()
				elemPath := fmt.Sprintf("%s[%s]", fieldPath, formatElemLabel(elem, idField, i))
				validateExternalFieldModes(elem, elemPath, errs)
			}
		} else {
			validateExternalFieldModes(v.Message(), fieldPath, errs)
		}
		return true
	})
}

// ReconcileExternalConfig merges external over existing according to FieldMeta
// external_config policies, preserving runtime-owned state and flagging repo URI
// changes that require GUID verification before applying.
func ReconcileExternalConfig(existing, external *v1.Config, identityOverride *v1.PrivateKey) (merged *v1.Config, changed bool, pendingURIs map[string]PendingURIMigration, err error) {
	if external == nil {
		return nil, false, nil, errors.New("external config is nil")
	}

	var extErr error
	validateExternalFieldModes(external.ProtoReflect(), "", &extErr)
	if e := validationutil.ValidateID(external.Instance, validationutil.IDMaxLen); errors.Is(e, validationutil.ErrEmpty) {
		extErr = multierror.Append(extErr, fmt.Errorf("instance ID is required in external config: %w", e))
	}
	if extErr != nil {
		return nil, false, nil, extErr
	}

	if existing == nil {
		existing = NewDefaultConfig()
	}

	merged = proto.Clone(external).(*v1.Config)

	// Preserve EXTERNAL_CONFIG_RUNTIME_OWNED fields (e.g. modno, version, sync.identity).
	copyRuntimeOwnedFields(merged.ProtoReflect(), existing.ProtoReflect())

	if identityOverride != nil {
		if merged.Multihost == nil {
			merged.Multihost = &v1.Multihost{}
		}
		merged.Multihost.Identity = proto.Clone(identityOverride).(*v1.PrivateKey)
	}

	if merged.Version == 0 {
		merged.Version = migrations.CurrentVersion
	}
	if _, err := PopulateRequiredFields(merged); err != nil {
		return nil, false, nil, fmt.Errorf("populate required fields: %w", err)
	}

	// Ensure any EXTERNAL_CONFIG_DISALLOWED fields are cleared.
	clearDisallowedFields(merged.ProtoReflect())

	// Preserve EXTERNAL_CONFIG_RUNTIME_DEFAULT fields omitted in external config
	// (e.g. DockerContainerTarget compose labels & cached_direct_paths) across nested/repeated messages.
	copyRuntimeDefaultFields(merged.ProtoReflect(), existing.ProtoReflect())

	// Preserve cached Docker direct paths in plan.Paths across SIGHUP reloads when omitted externally.
	for _, plan := range merged.Plans {
		if plan.GetDocker() != nil && len(plan.Paths) == 0 {
			plan.Paths = unionDockerCachedDirectPaths(plan.GetDocker().GetContainers())
		}
	}

	// Preserve discovered repo GUIDs by repo ID when the URI is unchanged, and
	// defer URI changes on already-initialized repos until GUID verification passes.
	pendingURIs = make(map[string]PendingURIMigration)
	for i, extRepo := range merged.Repos {
		if extRepo.Guid != "" {
			continue
		}
		oldRepo := FindRepo(existing, extRepo.Id)
		if oldRepo == nil || oldRepo.OriginInstanceId != "" || oldRepo.Guid == "" {
			continue
		}
		if extRepo.Uri == oldRepo.Uri {
			extRepo.Guid = oldRepo.Guid
			continue
		}
		pendingURIs[extRepo.Id] = PendingURIMigration{
			Repo:         proto.Clone(extRepo).(*v1.Repo),
			ExpectedGUID: oldRepo.Guid,
		}
		merged.Repos[i] = proto.Clone(oldRepo).(*v1.Repo)
	}

	if err := ValidateConfig(merged); err != nil {
		return nil, false, nil, fmt.Errorf("validate reconciled config: %w", err)
	}

	if configsEqualIgnoringModno(existing, merged) {
		merged.Modno = existing.Modno
		return merged, false, pendingURIs, nil
	}

	merged.Modno = existing.Modno + 1
	return merged, true, pendingURIs, nil
}

func copyFieldValue(dst, src protoreflect.Message, fd protoreflect.FieldDescriptor) {
	if fd.IsList() {
		srcList := src.Get(fd).List()
		dstList := dst.Mutable(fd).List()
		dstList.Truncate(0)
		for j := 0; j < srcList.Len(); j++ {
			item := srcList.Get(j)
			if fd.Message() != nil {
				item = protoreflect.ValueOfMessage(proto.Clone(item.Message().Interface()).ProtoReflect())
			} else if fd.Kind() == protoreflect.BytesKind {
				item = protoreflect.ValueOfBytes(append([]byte(nil), item.Bytes()...))
			}
			dstList.Append(item)
		}
		return
	}
	dst.Set(fd, cloneFieldValue(fd, src.Get(fd)))
}

func copyRuntimeOwnedFields(dst, src protoreflect.Message) bool {
	copiedAny := false
	fields := dst.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if getFieldMeta(fd).GetExternalConfig() == v1.ExternalConfigMode_EXTERNAL_CONFIG_RUNTIME_OWNED {
			if src.Has(fd) {
				copyFieldValue(dst, src, fd)
				copiedAny = true
			} else {
				dst.Clear(fd)
			}
			continue
		}
		if fd.IsMap() || fd.IsList() || fd.Message() == nil || !src.Has(fd) {
			continue
		}
		if dst.Has(fd) {
			if copyRuntimeOwnedFields(dst.Mutable(fd).Message(), src.Get(fd).Message()) {
				copiedAny = true
			}
		} else {
			scratch := dst.NewField(fd).Message()
			if copyRuntimeOwnedFields(scratch, src.Get(fd).Message()) {
				dst.Set(fd, protoreflect.ValueOfMessage(scratch))
				copiedAny = true
			}
		}
	}
	return copiedAny
}

func copyRuntimeDefaultFields(dst, src protoreflect.Message) bool {
	copiedAny := false
	fields := dst.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		// v1.Repo.guid is handled explicitly in ReconcileExternalConfig so URI changes undergo GUID verification.
		if fd.FullName() == "v1.Repo.guid" {
			continue
		}
		if getFieldMeta(fd).GetExternalConfig() == v1.ExternalConfigMode_EXTERNAL_CONFIG_RUNTIME_DEFAULT {
			if !dst.Has(fd) && src.Has(fd) {
				copyFieldValue(dst, src, fd)
				copiedAny = true
			}
			continue
		}
		if fd.IsMap() || fd.Message() == nil || !dst.Has(fd) || !src.Has(fd) {
			continue
		}
		if fd.IsList() {
			dstList := dst.Get(fd).List()
			srcList := src.Get(fd).List()
			if dstList.Len() == 0 || srcList.Len() == 0 {
				continue
			}
			idField := findIdentityKeyField(fd.Message())
			if idField != nil {
				srcByKey := make(map[string]protoreflect.Message, srcList.Len())
				for j := 0; j < srcList.Len(); j++ {
					elem := srcList.Get(j).Message()
					if key := elem.Get(idField).String(); key != "" {
						srcByKey[key] = elem
					}
				}
				for j := 0; j < dstList.Len(); j++ {
					dstElem := dstList.Get(j).Message()
					if key := dstElem.Get(idField).String(); key != "" {
						if srcElem, ok := srcByKey[key]; ok {
							if copyRuntimeDefaultFields(dstElem, srcElem) {
								copiedAny = true
							}
						}
					}
				}
			} else {
				limit := min(dstList.Len(), srcList.Len())
				for j := 0; j < limit; j++ {
					if copyRuntimeDefaultFields(dstList.Get(j).Message(), srcList.Get(j).Message()) {
						copiedAny = true
					}
				}
			}
		} else {
			if copyRuntimeDefaultFields(dst.Mutable(fd).Message(), src.Get(fd).Message()) {
				copiedAny = true
			}
		}
	}
	return copiedAny
}

func unionDockerCachedDirectPaths(targets []*v1.DockerContainerTarget) []string {
	seen := make(map[string]struct{})
	var paths []string
	for _, target := range targets {
		for _, p := range target.GetCachedDirectPaths() {
			if p == "" {
				continue
			}
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				paths = append(paths, p)
			}
		}
	}
	slices.Sort(paths)
	return paths
}

func clearDisallowedFields(msg protoreflect.Message) {
	var toClear []protoreflect.FieldDescriptor
	msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if getFieldMeta(fd).GetExternalConfig() == v1.ExternalConfigMode_EXTERNAL_CONFIG_DISALLOWED {
			toClear = append(toClear, fd)
			return true
		}
		if fd.IsMap() || fd.Message() == nil {
			return true
		}
		if fd.IsList() {
			list := v.List()
			for i := 0; i < list.Len(); i++ {
				clearDisallowedFields(list.Get(i).Message())
			}
		} else {
			clearDisallowedFields(v.Message())
		}
		return true
	})
	for _, fd := range toClear {
		msg.Clear(fd)
	}
}

func configsEqualIgnoringModno(a, b *v1.Config) bool {
	if a == nil || b == nil {
		return a == b
	}
	ac := proto.Clone(a).(*v1.Config)
	bc := proto.Clone(b).(*v1.Config)
	ac.Modno = 0
	bc.Modno = 0
	return proto.Equal(ac, bc)
}

func pendingURIMapsEqual(a, b map[string]PendingURIMigration) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.ExpectedGUID != vb.ExpectedGUID || !proto.Equal(va.Repo, vb.Repo) {
			return false
		}
	}
	return true
}
