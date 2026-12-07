package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/secret"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	// SealedSecretPrefix marks AEAD-sealed secret tokens exchanged over the config API.
	SealedSecretPrefix = "backrest:sealed:v1:"
	sealHKDFInfo       = "backrest-network-redaction-seal-v1"
)

// ErrInvalidSealedSecret is returned when a field carrying SealedSecretPrefix
// fails authenticated decryption (e.g. forged, corrupted, re-keyed, or moved across entities).
var ErrInvalidSealedSecret = errors.New("invalid or corrupted sealed secret")

var (
	ephemeralSealKeyOnce sync.Once
	ephemeralSealKey     [32]byte
)

func getEphemeralSealKey() []byte {
	ephemeralSealKeyOnce.Do(func() {
		if _, err := io.ReadFull(rand.Reader, ephemeralSealKey[:]); err != nil {
			panic(fmt.Sprintf("failed to generate ephemeral seal key: %v", err))
		}
	})
	return ephemeralSealKey[:]
}

func newSealAEAD(cfg *v1.Config) (cipher.AEAD, error) {
	var key []byte
	if id := cfg.GetMultihost().GetIdentity(); id != nil && id.GetEd25519Priv() != "" {
		priv := ""
		expanded, err := ExpandSecrets(id)
		if err != nil {
			zap.S().Warnf("failed to expand multihost identity for seal key derivation, falling back to ephemeral seal key: %v", err)
		} else {
			priv = strings.TrimSpace(expanded.GetEd25519Priv())
		}
		if priv != "" {
			derived, err := hkdf.Key(sha256.New, []byte(priv), nil, sealHKDFInfo, 32)
			if err != nil {
				return nil, fmt.Errorf("derive seal key: %w", err)
			}
			key = derived
		}
	}
	if key == nil {
		key = getEphemeralSealKey()
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM cipher: %w", err)
	}
	return aead, nil
}

// SanitizeForNetwork clones config and strips or AEAD-seals fields annotated with
// v1.NetworkRedaction options before sending the config to UI clients.
func SanitizeForNetwork(config *v1.Config) *v1.Config {
	if config == nil {
		return nil
	}
	aead, err := newSealAEAD(config)
	if err != nil {
		panic(fmt.Sprintf("sanitize config: %v", err))
	}
	clone := proto.Clone(config).(*v1.Config)
	if id := clone.GetMultihost().GetIdentity(); id != nil && id.GetKeyid() == "" {
		if pk, err := ResolvePrivateKey(config.GetMultihost().GetIdentity()); err == nil {
			id.Keyid = pk.KeyID()
		}
	}
	sanitizeMessage(clone.ProtoReflect(), "", aead)
	return clone
}

func messageEntityScope(msg protoreflect.Message, parentScope string) string {
	if idField := findIdentityKeyField(msg.Descriptor()); idField != nil {
		return string(msg.Descriptor().FullName()) + ":" + msg.Get(idField).String()
	}
	return parentScope
}

func fieldSealAAD(entityScope string, fd protoreflect.FieldDescriptor) []byte {
	return []byte(entityScope + "/" + string(fd.FullName()))
}

func sealStringValue(aead cipher.AEAD, aad []byte, plaintext string) string {
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		panic(fmt.Sprintf("generate seal nonce: %v", err))
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), aad)
	return SealedSecretPrefix + base64.RawURLEncoding.EncodeToString(sealed)
}

func unsealStringValue(aead cipher.AEAD, aad []byte, value string) (string, error) {
	encoded := strings.TrimPrefix(value, SealedSecretPrefix)
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("%w: decode token: %v", ErrInvalidSealedSecret, err)
	}
	nonceSize := aead.NonceSize()
	if len(raw) < nonceSize {
		return "", fmt.Errorf("%w: token too short", ErrInvalidSealedSecret)
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidSealedSecret, err)
	}
	return string(plaintext), nil
}

func sanitizeMessage(msg protoreflect.Message, parentScope string, aead cipher.AEAD) {
	scope := messageEntityScope(msg, parentScope)
	fields := msg.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !msg.Has(fd) {
			continue
		}
		v := msg.Get(fd)
		meta := getFieldMeta(fd)
		switch meta.GetRedaction() {
		case v1.NetworkRedaction_NETWORK_REDACTION_STRIP:
			msg.Clear(fd)
			continue
		case v1.NetworkRedaction_NETWORK_REDACTION_SEAL:
			if fd.Kind() == protoreflect.StringKind {
				aad := fieldSealAAD(scope, fd)
				if fd.IsList() {
					list := v.List()
					for j := 0; j < list.Len(); j++ {
						if s := list.Get(j).String(); s != "" {
							if meta.GetAllowSecretExpansion() && secret.IsPureReference(s) {
								continue
							}
							list.Set(j, protoreflect.ValueOfString(sealStringValue(aead, aad, s)))
						}
					}
					continue
				}
				if !fd.IsMap() {
					if s := v.String(); s != "" {
						if meta.GetAllowSecretExpansion() && secret.IsPureReference(s) {
							continue
						}
						msg.Set(fd, protoreflect.ValueOfString(sealStringValue(aead, aad, s)))
					}
					continue
				}
			}
		}

		if fd.IsMap() || fd.Message() == nil {
			continue
		}

		if fd.IsList() {
			list := v.List()
			for j := 0; j < list.Len(); j++ {
				sanitizeMessage(list.Get(j).Message(), scope, aead)
			}
		} else {
			sanitizeMessage(v.Message(), scope, aead)
		}
	}
}

// RehydrateNetworkSanitizedConfig clones sanitized, restores stripped fields from full,
// and AEAD-unseals any sealed fields using the key derived from full.
func RehydrateNetworkSanitizedConfig(sanitized *v1.Config, full *v1.Config) (*v1.Config, error) {
	if sanitized == nil {
		return nil, nil
	}
	clone := proto.Clone(sanitized).(*v1.Config)
	if full != nil {
		rehydrateStrippedFields(clone.ProtoReflect(), full.ProtoReflect())
	}
	if err := UnsealMessage(clone, full); err != nil {
		return nil, err
	}
	return clone, nil
}

// UnsealMessage decrypts any NETWORK_REDACTION_SEAL fields in msg in place using
// the key derived from full. Plaintext values without SealedSecretPrefix are untouched.
func UnsealMessage(msg proto.Message, full *v1.Config) error {
	if msg == nil || !msg.ProtoReflect().IsValid() {
		return nil
	}
	aead, err := newSealAEAD(full)
	if err != nil {
		return err
	}
	return unsealMessage(msg.ProtoReflect(), "", aead)
}

func unsealMessage(msg protoreflect.Message, parentScope string, aead cipher.AEAD) error {
	scope := messageEntityScope(msg, parentScope)
	fields := msg.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !msg.Has(fd) {
			continue
		}
		v := msg.Get(fd)
		if getFieldMeta(fd).GetRedaction() == v1.NetworkRedaction_NETWORK_REDACTION_SEAL && fd.Kind() == protoreflect.StringKind {
			aad := fieldSealAAD(scope, fd)
			if fd.IsList() {
				list := v.List()
				for j := 0; j < list.Len(); j++ {
					s := list.Get(j).String()
					if !strings.HasPrefix(s, SealedSecretPrefix) {
						continue
					}
					plain, err := unsealStringValue(aead, aad, s)
					if err != nil {
						return fmt.Errorf("field %s[%d]: %w", fd.FullName(), j, err)
					}
					list.Set(j, protoreflect.ValueOfString(plain))
				}
				continue
			}
			if !fd.IsMap() {
				s := v.String()
				if strings.HasPrefix(s, SealedSecretPrefix) {
					plain, err := unsealStringValue(aead, aad, s)
					if err != nil {
						return fmt.Errorf("field %s: %w", fd.FullName(), err)
					}
					msg.Set(fd, protoreflect.ValueOfString(plain))
				}
				continue
			}
		}

		if fd.IsMap() || fd.Message() == nil {
			continue
		}

		if fd.IsList() {
			list := v.List()
			for j := 0; j < list.Len(); j++ {
				if err := unsealMessage(list.Get(j).Message(), scope, aead); err != nil {
					return err
				}
			}
		} else {
			if err := unsealMessage(v.Message(), scope, aead); err != nil {
				return err
			}
		}
	}
	return nil
}

func rehydrateStrippedFields(dst, src protoreflect.Message) {
	fields := dst.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if getFieldMeta(fd).GetRedaction() == v1.NetworkRedaction_NETWORK_REDACTION_STRIP {
			if !dst.Has(fd) && src.Has(fd) {
				dst.Set(fd, cloneFieldValue(fd, src.Get(fd)))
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
				srcByKey := indexListByIdentityKey(srcList, idField)
				for j := 0; j < dstList.Len(); j++ {
					dstElem := dstList.Get(j).Message()
					if key := dstElem.Get(idField).String(); key != "" {
						if srcElem, ok := srcByKey[key]; ok {
							rehydrateStrippedFields(dstElem, srcElem)
						}
					}
				}
			} else {
				limit := min(dstList.Len(), srcList.Len())
				for j := 0; j < limit; j++ {
					rehydrateStrippedFields(dstList.Get(j).Message(), srcList.Get(j).Message())
				}
			}
		} else {
			rehydrateStrippedFields(dst.Mutable(fd).Message(), src.Get(fd).Message())
		}
	}
}

func cloneFieldValue(fd protoreflect.FieldDescriptor, v protoreflect.Value) protoreflect.Value {
	if !fd.IsList() && !fd.IsMap() && fd.Message() != nil {
		return protoreflect.ValueOfMessage(proto.Clone(v.Message().Interface()).ProtoReflect())
	}
	if fd.Kind() == protoreflect.BytesKind && !fd.IsList() {
		b := append([]byte(nil), v.Bytes()...)
		return protoreflect.ValueOfBytes(b)
	}
	return v
}
