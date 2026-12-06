package rusticinstaller

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Official rustic minisign public key published in rustic-rs/rustic Cargo.toml ([package.metadata.binstall.signing]).
const rusticMinisignPubKey = "RWSWSCEJEEacVeCy0va71hlrVtiW8YzMzOyJeso0Bfy/ZXq5OryWi/8T"

func verifySHA256(computedHex string, sha256File []byte) error {
	fields := strings.Fields(string(sha256File))
	if len(fields) == 0 {
		return errors.New("empty sha256 file")
	}
	expected := strings.ToLower(fields[0])
	if !strings.EqualFold(computedHex, expected) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", computedHex, expected)
	}
	return nil
}

// verifyMinisign verifies a prehashed ("ED") minisign signature against a BLAKE2b-512 digest.
func verifyMinisign(pubkeyB64 string, blake2b512Hash []byte, sigData []byte) error {
	pubBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubkeyB64))
	if err != nil {
		return fmt.Errorf("decode minisign public key: %w", err)
	}
	if len(pubBytes) != 2+8+ed25519.PublicKeySize || string(pubBytes[:2]) != "Ed" {
		return fmt.Errorf("invalid minisign public key format")
	}
	pubKeyID := pubBytes[2:10]
	pubKey := ed25519.PublicKey(pubBytes[10:])

	rawLines := strings.Split(strings.ReplaceAll(string(sigData), "\r\n", "\n"), "\n")
	var lines []string
	for _, line := range rawLines {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) < 4 {
		return fmt.Errorf("invalid minisign signature: expected 4 lines, got %d", len(lines))
	}

	sigBytes, err := base64.StdEncoding.DecodeString(lines[1])
	if err != nil {
		return fmt.Errorf("decode minisign signature: %w", err)
	}
	if len(sigBytes) != 2+8+ed25519.SignatureSize {
		return fmt.Errorf("invalid minisign signature length: %d", len(sigBytes))
	}
	if string(sigBytes[:2]) != "ED" {
		return fmt.Errorf("unsupported minisign signature algorithm %q (expected prehashed ED)", string(sigBytes[:2]))
	}
	if !slices.Equal(sigBytes[2:10], pubKeyID) {
		return fmt.Errorf("minisign key ID mismatch")
	}
	sig := sigBytes[10:]

	const trustedPrefix = "trusted comment: "
	if !strings.HasPrefix(lines[2], trustedPrefix) {
		return fmt.Errorf("invalid minisign trusted comment line")
	}
	trustedComment := strings.TrimPrefix(lines[2], trustedPrefix)

	globalSig, err := base64.StdEncoding.DecodeString(lines[3])
	if err != nil {
		return fmt.Errorf("decode minisign global signature: %w", err)
	}
	if len(globalSig) != ed25519.SignatureSize {
		return fmt.Errorf("invalid minisign global signature length: %d", len(globalSig))
	}

	if !ed25519.Verify(pubKey, blake2b512Hash, sig) {
		return errors.New("minisign file signature verification failed")
	}

	globalMsg := append(slices.Clone(sig), []byte(trustedComment)...)
	if !ed25519.Verify(pubKey, globalMsg, globalSig) {
		return errors.New("minisign global signature verification failed")
	}

	return nil
}
