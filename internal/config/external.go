package config

import (
	"bytes"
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

	// When external config omits plan.Paths, Docker plans derive Paths from their cached
	// container paths; non-Docker plans keep Paths cleared rather than retaining stale paths.
	for _, plan := range merged.Plans {
		if len(FindPlan(external, plan.Id).GetPaths()) != 0 {
			continue
		}
		if plan.GetDocker() != nil {
			plan.Paths = unionDockerCachedDirectPaths(plan.GetDocker().GetContainers())
		} else {
			plan.Paths = nil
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

type externalWriteTracker struct {
	modnoChanged          bool
	nonModnoRuntimeChange bool
}

// validateExternalWrite verifies that transitioning from before to after only mutates
// fields permitted in external config mode (unpinned EXTERNAL_CONFIG_RUNTIME_DEFAULT
// fields and non-pinned EXTERNAL_CONFIG_RUNTIME_OWNED fields).
func validateExternalWrite(before, after, external *v1.Config, identityOverride *v1.PrivateKey) error {
	if before == nil || after == nil {
		return fmt.Errorf("%w: missing config state", ErrConfigReadOnly)
	}

	var track externalWriteTracker
	var extMsg protoreflect.Message
	if external != nil {
		extMsg = external.ProtoReflect()
	}
	if err := checkMessageWriteAllowed(
		before.ProtoReflect(),
		after.ProtoReflect(),
		extMsg,
		identityOverride != nil,
		"",
		&track,
	); err != nil {
		return err
	}
	if track.modnoChanged && !track.nonModnoRuntimeChange {
		return fmt.Errorf("%w: no runtime-mutable fields changed", ErrConfigReadOnly)
	}
	return nil
}

func checkMessageWriteAllowed(before, after, ext protoreflect.Message, identityPinned bool, path string, track *externalWriteTracker) error {
	fields := before.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		bHas := before.Has(fd)
		aHas := after.Has(fd)
		if !bHas && !aHas {
			continue
		}

		fieldPath := joinFieldPath(path, fd.JSONName())
		mode := getFieldMeta(fd).GetExternalConfig()
		extHas := ext != nil && ext.IsValid() && ext.Has(fd)

		switch mode {
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_DISALLOWED:
			if aHas || bHas {
				return fmt.Errorf("%w: field %q is disallowed in external config mode", ErrConfigReadOnly, fieldPath)
			}
			continue

		case v1.ExternalConfigMode_EXTERNAL_CONFIG_RUNTIME_OWNED:
			if bHas == aHas && (!bHas || fieldValuesEqual(fd, before.Get(fd), after.Get(fd))) {
				continue
			}
			if fd.FullName() == "v1.Multihost.identity" && (identityPinned || bHas) {
				return fmt.Errorf("%w: field %q is runtime-owned and cannot be replaced", ErrConfigReadOnly, fieldPath)
			}
			if fd.FullName() == "v1.Config.modno" {
				track.modnoChanged = true
			} else {
				track.nonModnoRuntimeChange = true
			}
			continue

		case v1.ExternalConfigMode_EXTERNAL_CONFIG_RUNTIME_DEFAULT:
			if bHas == aHas && (!bHas || fieldValuesEqual(fd, before.Get(fd), after.Get(fd))) {
				continue
			}
			if extHas {
				return fmt.Errorf("%w: field %q is pinned by external config", ErrConfigReadOnly, fieldPath)
			}
			track.nonModnoRuntimeChange = true
			continue
		}

		// EXTERNAL_CONFIG_MANAGED (default): must remain identical to external state.
		if bHas != aHas {
			return fmt.Errorf("%w: field %q cannot be modified in external config mode", ErrConfigReadOnly, fieldPath)
		}
		if !bHas {
			continue
		}

		bVal := before.Get(fd)
		aVal := after.Get(fd)

		if fd.IsList() && !fd.IsMap() && fd.Message() != nil {
			bList := bVal.List()
			aList := aVal.List()
			if bList.Len() != aList.Len() {
				return fmt.Errorf("%w: field %q cannot be modified in external config mode", ErrConfigReadOnly, fieldPath)
			}

			idField := findIdentityKeyField(fd.Message())
			var extByKey map[string]protoreflect.Message
			var extList protoreflect.List
			if extHas {
				extList = ext.Get(fd).List()
				if idField != nil {
					extByKey = make(map[string]protoreflect.Message, extList.Len())
					for j := 0; j < extList.Len(); j++ {
						elem := extList.Get(j).Message()
						if key := elem.Get(idField).String(); key != "" {
							extByKey[key] = elem
						}
					}
				}
			}

			for j := 0; j < bList.Len(); j++ {
				bElem := bList.Get(j).Message()
				aElem := aList.Get(j).Message()
				elemPath := fmt.Sprintf("%s[%s]", fieldPath, formatElemLabel(bElem, idField, j))

				var extElem protoreflect.Message
				if idField != nil {
					bKey := bElem.Get(idField).String()
					aKey := aElem.Get(idField).String()
					if bKey != aKey {
						return fmt.Errorf("%w: field %q cannot be modified in external config mode", ErrConfigReadOnly, elemPath)
					}
					if extByKey != nil && bKey != "" {
						extElem = extByKey[bKey]
					}
				} else if extList != nil && j < extList.Len() {
					extElem = extList.Get(j).Message()
				}

				if err := checkMessageWriteAllowed(bElem, aElem, extElem, identityPinned, elemPath, track); err != nil {
					return err
				}
			}
			continue
		}

		if !fd.IsMap() && !fd.IsList() && fd.Message() != nil {
			var extSub protoreflect.Message
			if extHas {
				extSub = ext.Get(fd).Message()
			}
			if err := checkMessageWriteAllowed(bVal.Message(), aVal.Message(), extSub, identityPinned, fieldPath, track); err != nil {
				return err
			}
			continue
		}

		if !fieldValuesEqual(fd, bVal, aVal) {
			return fmt.Errorf("%w: field %q cannot be modified in external config mode", ErrConfigReadOnly, fieldPath)
		}
	}
	return nil
}

func fieldValuesEqual(fd protoreflect.FieldDescriptor, v1, v2 protoreflect.Value) bool {
	if fd.IsList() {
		l1 := v1.List()
		l2 := v2.List()
		if l1.Len() != l2.Len() {
			return false
		}
		for i := 0; i < l1.Len(); i++ {
			if !singularValuesEqual(fd, l1.Get(i), l2.Get(i)) {
				return false
			}
		}
		return true
	}
	if fd.IsMap() {
		m1 := v1.Map()
		m2 := v2.Map()
		if m1.Len() != m2.Len() {
			return false
		}
		valDesc := fd.MapValue()
		equal := true
		m1.Range(func(k protoreflect.MapKey, val1 protoreflect.Value) bool {
			if !m2.Has(k) {
				equal = false
				return false
			}
			val2 := m2.Get(k)
			if !singularValuesEqual(valDesc, val1, val2) {
				equal = false
				return false
			}
			return true
		})
		return equal
	}
	return singularValuesEqual(fd, v1, v2)
}

func singularValuesEqual(fd protoreflect.FieldDescriptor, v1, v2 protoreflect.Value) bool {
	if fd.Message() != nil {
		return proto.Equal(v1.Message().Interface(), v2.Message().Interface())
	}
	if fd.Kind() == protoreflect.BytesKind {
		return bytes.Equal(v1.Bytes(), v2.Bytes())
	}
	return v1.Equal(v2)
}
