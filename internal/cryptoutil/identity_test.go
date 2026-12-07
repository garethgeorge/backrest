package cryptoutil

import (
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestGenerateKeypair(t *testing.T) {
	privateKey, err := GeneratePrivateKey()
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}

	if len(privateKey.Ed25519Priv) == 0 {
		t.Fatalf("must populate private key")
	}

	if len(privateKey.Ed25519Pub) == 0 {
		t.Fatalf("must populate public key")
	}

	if !strings.HasPrefix(privateKey.Keyid, "ed25519.") {
		t.Fatalf("expected keyid to use ed25519. prefix, got %q", privateKey.Keyid)
	}
}

func TestLoadKey(t *testing.T) {
	privateKey, err := GeneratePrivateKey()
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}

	if _, err := NewPrivateKey(privateKey); err != nil {
		t.Fatalf("failed to load key: %v", err)
	}

	t.Run("derives keyid and ed25519pub from padded seed-only PrivateKey", func(t *testing.T) {
		seed, err := base64.RawStdEncoding.DecodeString(privateKey.Ed25519Priv)
		if err != nil || len(seed) != ed25519.SeedSize {
			t.Fatalf("decode seed: %v (len=%d)", err, len(seed))
		}
		padded := base64.StdEncoding.EncodeToString(seed) + "\n"
		pk, err := NewPrivateKey(&v1.PrivateKey{Ed25519Priv: padded})
		if err != nil {
			t.Fatalf("NewPrivateKey(seed-only) error: %v", err)
		}
		if pk.KeyID() != privateKey.Keyid {
			t.Fatalf("KeyID() = %q, want %q", pk.KeyID(), privateKey.Keyid)
		}
		if gotPub := pk.PublicKeyProto().Ed25519Pub; gotPub != privateKey.Ed25519Pub {
			t.Fatalf("Ed25519Pub = %q, want %q", gotPub, privateKey.Ed25519Pub)
		}
	})

	t.Run("rejects mismatched keyid or public key", func(t *testing.T) {
		other, err := GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewPrivateKey(&v1.PrivateKey{
			Keyid:       other.Keyid,
			Ed25519Priv: privateKey.Ed25519Priv,
		}); err == nil {
			t.Fatal("expected error when keyId does not match derived key")
		}
		if _, err := NewPrivateKey(&v1.PrivateKey{
			Ed25519Priv: privateKey.Ed25519Priv,
			Ed25519Pub:  other.Ed25519Pub,
		}); err == nil {
			t.Fatal("expected error when ed25519pub does not match derived key")
		}
	})
}

func TestSignAndVerify(t *testing.T) {
	privateKey, err := GeneratePrivateKey()
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}

	key, err := NewPrivateKey(privateKey)
	if err != nil {
		t.Fatalf("failed to load key: %v", err)
	}

	message := "hello world!"
	signature, err := key.Sign([]byte(message))
	if err != nil {
		t.Fatalf("failed to sign message: %v", err)
	}

	if err := key.Verify([]byte(message), signature); err != nil {
		t.Fatalf("failed to verify message: %v", err)
	}
}
