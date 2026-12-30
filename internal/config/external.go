package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/hashicorp/go-multierror"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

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
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_LOCAL_STATE:
			*errs = multierror.Append(*errs, fmt.Errorf("field %q is local state and cannot be set in external config", fieldPath))
			return true
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_FORBIDDEN:
			*errs = multierror.Append(*errs, fmt.Errorf("field %q is forbidden in external config mode", fieldPath))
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

func hashRepoURI(uri string) string {
	sum := sha256.Sum256([]byte(uri))
	return hex.EncodeToString(sum[:])
}

func syncRepoURIHashes(cfg, external *v1.Config) {
	if cfg == nil {
		return
	}
	hashes := make(map[string]string)
	for _, repo := range cfg.Repos {
		if repo.Guid == "" {
			continue
		}
		if FindRepo(external, repo.Id).GetGuid() != "" {
			continue
		}
		hashes[repo.Id] = hashRepoURI(repo.Uri)
	}
	cfg.ExternalConfigState = &v1.ExternalConfigState{
		RepoUriHashes: hashes,
	}
}

// ReconcileExternalConfig overlays external over existing according to FieldMeta
// external_config policies, preserving local state and unpinned pinnable fields,
// and failing fast if an initialized repo's URI changes while external config omits guid.
func ReconcileExternalConfig(existing, external *v1.Config) (*v1.Config, error) {
	if external == nil {
		return nil, errors.New("external config is nil")
	}

	var extErr error
	validateExternalFieldModes(external.ProtoReflect(), "", &extErr)
	if e := validationutil.ValidateInstanceID(external.Instance, validationutil.IDMaxLen); errors.Is(e, validationutil.ErrEmpty) {
		extErr = multierror.Append(extErr, fmt.Errorf("instance ID is required in external config: %w", e))
	}
	if extErr != nil {
		return nil, extErr
	}

	if existing == nil {
		existing = NewDefaultConfig()
	}

	merged := proto.Clone(external).(*v1.Config)

	// Preserve EXTERNAL_CONFIG_LOCAL_STATE fields (e.g. modno, version, external_config_state).
	copyLocalStateFields(merged.ProtoReflect(), existing.ProtoReflect())

	if merged.Version == 0 {
		merged.Version = migrations.CurrentVersion
	}

	// Preserve unpinned EXTERNAL_CONFIG_PINNABLE fields omitted in external config
	// (e.g. sync.identity, DockerContainerTarget metadata) across nested/repeated messages.
	copyPinnableFields(merged.ProtoReflect(), existing.ProtoReflect())

	if _, err := PopulateRequiredFields(merged); err != nil {
		return nil, fmt.Errorf("populate required fields: %w", err)
	}

	// Ensure any EXTERNAL_CONFIG_FORBIDDEN fields are cleared.
	clearForbiddenFields(merged.ProtoReflect())

	// Preserve discovered repo GUIDs when the URI is unchanged; fail fast with an
	// actionable error if an already-initialized repo's URI changes without pinning guid.
	for _, extRepo := range merged.Repos {
		if extRepo.Guid != "" {
			continue
		}
		oldRepo := FindRepo(existing, extRepo.Id)
		if oldRepo == nil || oldRepo.OriginInstanceId != "" || oldRepo.Guid == "" {
			continue
		}
		uriMatch := false
		if prevHash, ok := existing.GetExternalConfigState().GetRepoUriHashes()[extRepo.Id]; ok {
			uriMatch = prevHash == hashRepoURI(extRepo.Uri)
		} else {
			uriMatch = oldRepo.Uri == extRepo.Uri
		}
		if !uriMatch {
			return nil, fmt.Errorf(
				"repo %q URI changed while external config omits guid (previously discovered guid %q); set \"guid\": %q in external config to migrate the same repository, or use a new repo id",
				extRepo.Id, oldRepo.Guid, oldRepo.Guid,
			)
		}
		extRepo.Guid = oldRepo.Guid
	}

	syncRepoURIHashes(merged, external)

	if err := ValidateConfig(merged); err != nil {
		return nil, fmt.Errorf("validate reconciled config: %w", err)
	}

	normalizeLegacyHookConditions(merged)

	return merged, nil
}

func normalizeLegacyHookConditions(cfg *v1.Config) {
	normalize := func(hooks []*v1.Hook) {
		for _, h := range hooks {
			if h != nil && len(h.Triggers) == 0 && len(h.Conditions) > 0 {
				h.Triggers = spec.ConditionsToTriggers(h.Conditions)
				h.Conditions = nil
			}
		}
	}
	for _, r := range cfg.GetRepos() {
		if r != nil {
			normalize(r.Hooks)
		}
	}
	for _, p := range cfg.GetPlans() {
		if p != nil {
			normalize(p.Hooks)
		}
	}
}

// extractRuntimeState extracts only sparse runtime state from merged for persistence
// in the mutable store (config.json): EXTERNAL_CONFIG_LOCAL_STATE fields and
// EXTERNAL_CONFIG_PINNABLE fields omitted from external, keeping identity keys
// for repeated containers that hold runtime state. Declarative external-only and
// secret fields are never persisted into config.json.
func extractRuntimeState(merged, external *v1.Config) *v1.Config {
	if merged == nil {
		return nil
	}
	out := &v1.Config{}
	var extMsg protoreflect.Message
	if external != nil {
		extMsg = external.ProtoReflect()
	}
	extractMessageRuntimeState(out.ProtoReflect(), merged.ProtoReflect(), extMsg)
	return out
}

func extractMessageRuntimeState(dst, src, ext protoreflect.Message) bool {
	copiedAny := false
	fields := src.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !src.Has(fd) {
			continue
		}
		mode := getFieldMeta(fd).GetExternalConfig()
		extHas := ext != nil && ext.IsValid() && ext.Has(fd)

		switch mode {
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_LOCAL_STATE:
			copyFieldValue(dst, src, fd)
			copiedAny = true
			continue
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_PINNABLE:
			if !extHas {
				copyFieldValue(dst, src, fd)
				copiedAny = true
			}
			continue
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_FORBIDDEN:
			continue
		}

		// EXTERNAL_CONFIG_EXTERNAL_ONLY: never copy leaf values or scalar containers;
		// recurse into submessages only to carry runtime/unpinned-pinnable descendants.
		if fd.IsMap() || fd.Message() == nil {
			continue
		}

		if fd.IsList() {
			srcList := src.Get(fd).List()
			idField := findIdentityKeyField(fd.Message())
			var extByKey map[string]protoreflect.Message
			var extList protoreflect.List
			if extHas {
				extList = ext.Get(fd).List()
				extByKey = indexListByIdentityKey(extList, idField)
			}

			var dstList protoreflect.List
			for j := 0; j < srcList.Len(); j++ {
				srcElem := srcList.Get(j).Message()
				var extElem protoreflect.Message
				if idField != nil {
					if key := srcElem.Get(idField).String(); key != "" && extByKey != nil {
						extElem = extByKey[key]
					}
				} else if extList != nil && j < extList.Len() {
					extElem = extList.Get(j).Message()
				}

				elemOut := srcElem.New()
				if extractMessageRuntimeState(elemOut, srcElem, extElem) {
					if idField != nil && srcElem.Has(idField) {
						elemOut.Set(idField, srcElem.Get(idField))
					}
					if dstList == nil {
						dstList = dst.Mutable(fd).List()
					}
					dstList.Append(protoreflect.ValueOfMessage(elemOut))
					copiedAny = true
				}
			}
		} else {
			var extSub protoreflect.Message
			if extHas {
				extSub = ext.Get(fd).Message()
			}
			scratch := dst.NewField(fd).Message()
			if extractMessageRuntimeState(scratch, src.Get(fd).Message(), extSub) {
				dst.Set(fd, protoreflect.ValueOfMessage(scratch))
				copiedAny = true
			}
		}
	}
	return copiedAny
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

func copyLocalStateFields(dst, src protoreflect.Message) bool {
	copiedAny := false
	fields := dst.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if getFieldMeta(fd).GetExternalConfig() == v1.ExternalConfigMode_EXTERNAL_CONFIG_LOCAL_STATE {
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
			if copyLocalStateFields(dst.Mutable(fd).Message(), src.Get(fd).Message()) {
				copiedAny = true
			}
		} else {
			scratch := dst.NewField(fd).Message()
			if copyLocalStateFields(scratch, src.Get(fd).Message()) {
				dst.Set(fd, protoreflect.ValueOfMessage(scratch))
				copiedAny = true
			}
		}
	}
	return copiedAny
}

func copyPinnableFields(dst, src protoreflect.Message) bool {
	copiedAny := false
	fields := dst.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		// v1.Repo.guid is handled explicitly in ReconcileExternalConfig so URI changes fail fast.
		if fd.FullName() == "v1.Repo.guid" {
			continue
		}
		if getFieldMeta(fd).GetExternalConfig() == v1.ExternalConfigMode_EXTERNAL_CONFIG_PINNABLE {
			if !dst.Has(fd) && src.Has(fd) {
				copyFieldValue(dst, src, fd)
				copiedAny = true
			}
			continue
		}
		if fd.IsMap() || fd.Message() == nil || !src.Has(fd) {
			continue
		}

		if fd.IsList() {
			if !dst.Has(fd) {
				continue
			}
			dstList := dst.Get(fd).List()
			srcList := src.Get(fd).List()
			if dstList.Len() == 0 || srcList.Len() == 0 {
				continue
			}
			idField := findIdentityKeyField(fd.Message())
			if idField != nil {
				srcByKey := indexListByIdentityKey(srcList, idField)
				for j := 0; j < dstList.Len(); j++ {
					dstElem := dstList.Get(j).Message()
					if key := dstElem.Get(idField).String(); key != "" {
						if srcElem, ok := srcByKey[key]; ok {
							if copyPinnableFields(dstElem, srcElem) {
								copiedAny = true
							}
						}
					}
				}
			} else {
				limit := min(dstList.Len(), srcList.Len())
				for j := 0; j < limit; j++ {
					if copyPinnableFields(dstList.Get(j).Message(), srcList.Get(j).Message()) {
						copiedAny = true
					}
				}
			}
		} else {
			if dst.Has(fd) {
				if copyPinnableFields(dst.Mutable(fd).Message(), src.Get(fd).Message()) {
					copiedAny = true
				}
			} else {
				scratch := dst.NewField(fd).Message()
				if copyPinnableFields(scratch, src.Get(fd).Message()) {
					dst.Set(fd, protoreflect.ValueOfMessage(scratch))
					copiedAny = true
				}
			}
		}
	}
	return copiedAny
}

func clearForbiddenFields(msg protoreflect.Message) {
	var toClear []protoreflect.FieldDescriptor
	msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if getFieldMeta(fd).GetExternalConfig() == v1.ExternalConfigMode_EXTERNAL_CONFIG_FORBIDDEN {
			toClear = append(toClear, fd)
			return true
		}
		if fd.IsMap() || fd.Message() == nil {
			return true
		}
		if fd.IsList() {
			list := v.List()
			for i := 0; i < list.Len(); i++ {
				clearForbiddenFields(list.Get(i).Message())
			}
		} else {
			clearForbiddenFields(v.Message())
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

type externalWriteTracker struct {
	modnoChanged          bool
	nonModnoRuntimeChange bool
}

// validateExternalWrite verifies that transitioning from before to after only mutates
// fields permitted in external config mode (unpinned EXTERNAL_CONFIG_PINNABLE
// fields and mutable EXTERNAL_CONFIG_LOCAL_STATE fields).
func validateExternalWrite(before, after, external *v1.Config) error {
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

func checkMessageWriteAllowed(before, after, ext protoreflect.Message, path string, track *externalWriteTracker) error {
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
		case v1.ExternalConfigMode_EXTERNAL_CONFIG_FORBIDDEN:
			if aHas || bHas {
				return fmt.Errorf("%w: field %q is forbidden in external config mode", ErrConfigReadOnly, fieldPath)
			}
			continue

		case v1.ExternalConfigMode_EXTERNAL_CONFIG_LOCAL_STATE:
			if bHas == aHas && (!bHas || fieldValuesEqual(fd, before.Get(fd), after.Get(fd))) {
				continue
			}
			if fd.FullName() == "v1.Config.external_config_state" || fd.FullName() == "v1.Config.version" {
				return fmt.Errorf("%w: field %q cannot be modified directly", ErrConfigReadOnly, fieldPath)
			}
			if fd.FullName() == "v1.Config.modno" {
				track.modnoChanged = true
			} else {
				track.nonModnoRuntimeChange = true
			}
			continue

		case v1.ExternalConfigMode_EXTERNAL_CONFIG_PINNABLE:
			if bHas == aHas && (!bHas || fieldValuesEqual(fd, before.Get(fd), after.Get(fd))) {
				continue
			}
			if extHas {
				return fmt.Errorf("%w: field %q is pinned by external config", ErrConfigReadOnly, fieldPath)
			}
			if fd.FullName() == "v1.Multihost.identity" && bHas {
				return fmt.Errorf("%w: field %q cannot be replaced once initialized", ErrConfigReadOnly, fieldPath)
			}
			track.nonModnoRuntimeChange = true
			continue
		}

		// EXTERNAL_CONFIG_EXTERNAL_ONLY (default): must remain identical to external state.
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
				extByKey = indexListByIdentityKey(extList, idField)
			}

			var aByKey map[string]protoreflect.Message
			if idField != nil {
				var bad string
				if aByKey, bad = indexListByIdentityKeyStrict(aList, idField, true); bad != "" {
					return fmt.Errorf("%w: field %q cannot be modified in external config mode", ErrConfigReadOnly, fmt.Sprintf("%s[%s]", fieldPath, bad))
				}
			}

			for j := 0; j < bList.Len(); j++ {
				bElem := bList.Get(j).Message()
				aElem := aList.Get(j).Message()
				elemPath := fmt.Sprintf("%s[%s]", fieldPath, formatElemLabel(bElem, idField, j))

				var extElem protoreflect.Message
				if idField != nil {
					bKey := bElem.Get(idField).String()
					var ok bool
					if aElem, ok = aByKey[bKey]; !ok {
						return fmt.Errorf("%w: field %q cannot be modified in external config mode", ErrConfigReadOnly, elemPath)
					}
					if extByKey != nil && bKey != "" {
						extElem = extByKey[bKey]
					}
				} else if extList != nil && j < extList.Len() {
					extElem = extList.Get(j).Message()
				}

				if err := checkMessageWriteAllowed(bElem, aElem, extElem, elemPath, track); err != nil {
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
			if err := checkMessageWriteAllowed(bVal.Message(), aVal.Message(), extSub, fieldPath, track); err != nil {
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
