package cryptoutil

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"google.golang.org/protobuf/proto"
)

const keyIDPrefix = "ed25519."

type PublicKey struct {
	proto           *v1.PublicKey
	publicCryptoKey ed25519.PublicKey
}

// DeriveKeyID decodes a base64-encoded Ed25519 public key (padded or unpadded)
// and returns its canonical "ed25519.<sha256>" key ID.
func DeriveKeyID(ed25519PubB64 string) (string, error) {
	pubBytes, err := decodeBase64Key(ed25519PubB64)
	if err != nil {
		return "", fmt.Errorf("decode public key: %w", err)
	}
	if len(pubBytes) != ed25519.PublicKeySize {
		return "", fmt.Errorf("invalid ed25519 public key size: got %d, want %d", len(pubBytes), ed25519.PublicKeySize)
	}
	return deriveKeyId(ed25519.PublicKey(pubBytes)), nil
}

func decodeBase64Key(raw string) ([]byte, error) {
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(raw), "="))
}

func NewPublicKey(pubkey *v1.PublicKey) (*PublicKey, error) {
	if pubkey == nil {
		return nil, errors.New("public key is nil")
	}
	pubBytes, err := decodeBase64Key(pubkey.Ed25519Pub)
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(pubBytes) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid ed25519 public key size: got %d, want %d", len(pubBytes), ed25519.PublicKeySize)
	}

	edPubKey := ed25519.PublicKey(pubBytes)
	if derived := deriveKeyId(edPubKey); derived != pubkey.Keyid {
		return nil, fmt.Errorf("public key_id provided does not match the derived key: %s != %s", derived, pubkey.Keyid)
	}

	return &PublicKey{
		proto:           pubkey,
		publicCryptoKey: edPubKey,
	}, nil
}

func (pk *PublicKey) KeyID() string {
	return pk.proto.Keyid
}

func (pk *PublicKey) PublicKeyProto() *v1.PublicKey {
	return proto.Clone(pk.proto).(*v1.PublicKey)
}

func (pk *PublicKey) Verify(message, sig []byte) error {
	if !ed25519.Verify(pk.publicCryptoKey, message, sig) {
		return errors.New("signature verification failed")
	}
	return nil
}

type PrivateKey struct {
	*PublicKey
	proto            *v1.PrivateKey
	privateCryptoKey ed25519.PrivateKey
}

func NewPrivateKey(privkey *v1.PrivateKey) (*PrivateKey, error) {
	if privkey == nil {
		return nil, errors.New("private key is nil")
	}
	rawPriv := strings.TrimSpace(privkey.Ed25519Priv)
	if rawPriv == "" {
		return nil, errors.New("missing ed25519 private key")
	}
	seed, err := decodeBase64Key(rawPriv)
	if err != nil {
		return nil, fmt.Errorf("decode private key: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid ed25519 private key seed size: got %d, want %d", len(seed), ed25519.SeedSize)
	}
	edPrivKey := ed25519.NewKeyFromSeed(seed)
	derivedPub := edPrivKey.Public().(ed25519.PublicKey)
	derivedPubB64 := base64.RawStdEncoding.EncodeToString(derivedPub)
	derivedKeyID := deriveKeyId(derivedPub)

	if rawPub := strings.TrimSpace(privkey.Ed25519Pub); rawPub != "" {
		pubBytes, err := decodeBase64Key(rawPub)
		if err != nil {
			return nil, fmt.Errorf("decode public key: %w", err)
		}
		if len(pubBytes) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid ed25519 public key size: got %d, want %d", len(pubBytes), ed25519.PublicKeySize)
		}
		if !bytes.Equal(derivedPub, pubBytes) {
			return nil, errors.New("private key does not match public key")
		}
	}

	if rawKeyID := strings.TrimSpace(privkey.Keyid); rawKeyID != "" && rawKeyID != derivedKeyID {
		return nil, fmt.Errorf("public key_id provided does not match the derived key: %s != %s", derivedKeyID, rawKeyID)
	}

	normalized := &v1.PrivateKey{
		Keyid:       derivedKeyID,
		Ed25519Priv: base64.RawStdEncoding.EncodeToString(seed),
		Ed25519Pub:  derivedPubB64,
	}
	pubKey := &PublicKey{
		proto: &v1.PublicKey{
			Keyid:      derivedKeyID,
			Ed25519Pub: derivedPubB64,
		},
		publicCryptoKey: derivedPub,
	}

	return &PrivateKey{
		PublicKey:        pubKey,
		proto:            normalized,
		privateCryptoKey: edPrivKey,
	}, nil
}

func GeneratePrivateKey() (*v1.PrivateKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ed25519 key: %w", err)
	}

	return &v1.PrivateKey{
		Keyid:       deriveKeyId(pub),
		Ed25519Priv: base64.RawStdEncoding.EncodeToString(priv.Seed()),
		Ed25519Pub:  base64.RawStdEncoding.EncodeToString(pub),
	}, nil
}

// PrivateKeyFromSeed constructs and verifies a v1.PrivateKey from a 32-byte Ed25519 seed.
func PrivateKeyFromSeed(seed []byte) (*v1.PrivateKey, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid ed25519 private key seed size: got %d, want %d", len(seed), ed25519.SeedSize)
	}
	edPriv := ed25519.NewKeyFromSeed(seed)
	edPub := edPriv.Public().(ed25519.PublicKey)
	return &v1.PrivateKey{
		Keyid:       deriveKeyId(edPub),
		Ed25519Priv: base64.RawStdEncoding.EncodeToString(edPriv.Seed()),
		Ed25519Pub:  base64.RawStdEncoding.EncodeToString(edPub),
	}, nil
}

func (pk *PrivateKey) PrivateKeyProto() *v1.PrivateKey {
	return proto.Clone(pk.proto).(*v1.PrivateKey)
}

func (pk *PrivateKey) Sign(message []byte) ([]byte, error) {
	return ed25519.Sign(pk.privateCryptoKey, message), nil
}

func deriveKeyId(key ed25519.PublicKey) string {
	shasum := sha256.Sum256(key)
	return keyIDPrefix + base64.RawURLEncoding.EncodeToString(shasum[:])
}
