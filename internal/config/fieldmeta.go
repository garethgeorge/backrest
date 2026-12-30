package config

import (
	"errors"
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/hashicorp/go-multierror"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func getFieldMeta(fd protoreflect.FieldDescriptor) *v1.FieldMeta {
	if fd == nil {
		return nil
	}
	opts := fd.Options()
	if opts == nil || !proto.HasExtension(opts, v1.E_FieldMeta) {
		return nil
	}
	meta, _ := proto.GetExtension(opts, v1.E_FieldMeta).(*v1.FieldMeta)
	return meta
}

func findIdentityKeyField(md protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	if md == nil {
		return nil
	}
	fields := md.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if getFieldMeta(fd).GetIdentityKey() {
			return fd
		}
	}
	return nil
}

func indexListByIdentityKey(list protoreflect.List, idField protoreflect.FieldDescriptor) map[string]protoreflect.Message {
	byKey, _ := indexListByIdentityKeyStrict(list, idField, false)
	return byKey
}

func indexListByIdentityKeyStrict(list protoreflect.List, idField protoreflect.FieldDescriptor, strict bool) (map[string]protoreflect.Message, string) {
	if idField == nil || list == nil || list.Len() == 0 {
		return nil, ""
	}
	byKey := make(map[string]protoreflect.Message, list.Len())
	for i := 0; i < list.Len(); i++ {
		elem := list.Get(i).Message()
		if key := elem.Get(idField).String(); strict && (key == "" || byKey[key] != nil) {
			return nil, formatElemLabel(elem, idField, i)
		} else if key != "" {
			byKey[key] = elem
		}
	}
	return byKey, ""
}

func formatElemLabel(elem protoreflect.Message, idField protoreflect.FieldDescriptor, index int) string {
	if idField != nil && elem.Has(idField) {
		if id := elem.Get(idField).String(); id != "" {
			return id
		}
	}
	return fmt.Sprintf("%d", index)
}

func joinFieldPath(prefix, segment string) string {
	if prefix == "" {
		return segment
	}
	return prefix + "." + segment
}

// ValidateSecretExpressions walks all populated fields in cfg annotated with
// allow_secret_expansion and checks ${VAR} / ${file:...} syntax. When
// checkFiles is true, referenced secret files are also verified to be readable.
func ValidateSecretExpressions(cfg *v1.Config, checkFiles bool) error {
	if cfg == nil {
		return nil
	}
	var errs error
	validateSecretsInMessage(cfg.ProtoReflect(), "", checkFiles, &errs)
	return errs
}

func validateSecretsInMessage(msg protoreflect.Message, path string, checkFiles bool, errs *error) {
	msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		fieldPath := joinFieldPath(path, fd.JSONName())
		meta := getFieldMeta(fd)

		if meta.GetAllowSecretExpansion() {
			if fd.IsList() && fd.Kind() == protoreflect.StringKind {
				list := v.List()
				for i := 0; i < list.Len(); i++ {
					if e := secret.ValidateSyntax(list.Get(i).String(), checkFiles); e != nil {
						*errs = multierror.Append(*errs, fmt.Errorf("%s[%d]: %w", fieldPath, i, e))
					}
				}
			} else if !fd.IsList() && fd.Kind() == protoreflect.StringKind {
				if e := secret.ValidateSyntax(v.String(), checkFiles); e != nil {
					*errs = multierror.Append(*errs, fmt.Errorf("%s: %w", fieldPath, e))
				}
			}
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
				validateSecretsInMessage(elem, elemPath, checkFiles, errs)
			}
		} else {
			validateSecretsInMessage(v.Message(), fieldPath, checkFiles, errs)
		}
		return true
	})
}

// ExpandSecrets returns a clone of msg with all populated string and repeated string
// fields annotated with allow_secret_expansion expanded via secret.Expand.
func ExpandSecrets[T proto.Message](msg T) (T, error) {
	var zero T
	if any(msg) == nil || !msg.ProtoReflect().IsValid() {
		return zero, nil
	}
	cloned := proto.Clone(msg).(T)
	var errs error
	expandSecretsInMessage(cloned.ProtoReflect(), "", &errs)
	if errs != nil {
		return zero, errs
	}
	return cloned, nil
}

func expandSecretsInMessage(msg protoreflect.Message, path string, errs *error) {
	fields := msg.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !msg.Has(fd) {
			continue
		}
		v := msg.Get(fd)
		fieldPath := joinFieldPath(path, fd.JSONName())
		meta := getFieldMeta(fd)

		if meta.GetAllowSecretExpansion() {
			if fd.IsList() && fd.Kind() == protoreflect.StringKind {
				list := v.List()
				for j := 0; j < list.Len(); j++ {
					raw := list.Get(j).String()
					expanded, err := secret.Expand(raw)
					if err != nil {
						*errs = multierror.Append(*errs, fmt.Errorf("%s[%d]: %w", fieldPath, j, err))
						continue
					}
					if expanded != raw {
						list.Set(j, protoreflect.ValueOfString(expanded))
					}
				}
			} else if !fd.IsList() && !fd.IsMap() && fd.Kind() == protoreflect.StringKind {
				raw := v.String()
				expanded, err := secret.Expand(raw)
				if err != nil {
					*errs = multierror.Append(*errs, fmt.Errorf("%s: %w", fieldPath, err))
				} else if expanded != raw {
					msg.Set(fd, protoreflect.ValueOfString(expanded))
				}
			}
		}

		if fd.IsMap() || fd.Message() == nil {
			continue
		}

		if fd.IsList() {
			list := v.List()
			idField := findIdentityKeyField(fd.Message())
			for j := 0; j < list.Len(); j++ {
				elem := list.Get(j).Message()
				elemPath := fmt.Sprintf("%s[%s]", fieldPath, formatElemLabel(elem, idField, j))
				expandSecretsInMessage(elem, elemPath, errs)
			}
		} else {
			expandSecretsInMessage(v.Message(), fieldPath, errs)
		}
	}
}

// ResolvePrivateKey expands secret references in key (e.g. ${file:...} on
// Ed25519Priv) and parses and validates the resulting Ed25519 keypair.
func ResolvePrivateKey(key *v1.PrivateKey) (*cryptoutil.PrivateKey, error) {
	if key == nil {
		return nil, errors.New("private key is nil")
	}
	expanded, err := ExpandSecrets(key)
	if err != nil {
		return nil, err
	}
	return cryptoutil.NewPrivateKey(expanded)
}
