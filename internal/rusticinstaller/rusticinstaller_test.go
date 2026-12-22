package rusticinstaller

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/garethgeorge/backrest/internal/env"
	"golang.org/x/crypto/blake2b"
)

func TestRusticTargetTriple(t *testing.T) {
	cases := []struct {
		goos, goarch string
		want         string
		wantErr      bool
	}{
		{"linux", "amd64", "x86_64-unknown-linux-musl", false},
		{"linux", "arm64", "aarch64-unknown-linux-musl", false},
		{"linux", "arm", "armv7-unknown-linux-gnueabihf", false},
		{"linux", "386", "i686-unknown-linux-gnu", false},
		{"darwin", "amd64", "x86_64-apple-darwin", false},
		{"darwin", "arm64", "aarch64-apple-darwin", false},
		{"windows", "amd64", "x86_64-pc-windows-msvc", false},
		{"windows", "arm64", "x86_64-pc-windows-msvc", false},
		{"freebsd", "amd64", "", true},
	}

	for _, tc := range cases {
		got, err := rusticTargetTriple(tc.goos, tc.goarch)
		if (err != nil) != tc.wantErr {
			t.Errorf("rusticTargetTriple(%q, %q) error = %v, wantErr %v", tc.goos, tc.goarch, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("rusticTargetTriple(%q, %q) = %q, want %q", tc.goos, tc.goarch, got, tc.want)
		}
	}
}

func TestVerifySHA256(t *testing.T) {
	sum := "c7dc0772bb6e81f9acdcd7c2642c076c99455b20e3a57b2dfc1b7caee0035184"
	if err := verifySHA256(sum, []byte(sum+"  rustic.tar.gz\n")); err != nil {
		t.Fatalf("expected valid sha256 to succeed: %v", err)
	}
	if err := verifySHA256(strings.ToUpper(sum), []byte(sum+"  rustic.tar.gz\n")); err != nil {
		t.Fatalf("expected case-insensitive sha256 match to succeed: %v", err)
	}
	if err := verifySHA256(sum, []byte("000000  rustic.tar.gz\n")); err == nil {
		t.Fatalf("expected sha256 mismatch error")
	}
	if err := verifySHA256(sum, []byte("")); err == nil {
		t.Fatalf("expected empty sha256 file error")
	}
}

func TestVerifyMinisign(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyID := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}

	var pubRaw []byte
	pubRaw = append(pubRaw, []byte("Ed")...)
	pubRaw = append(pubRaw, keyID...)
	pubRaw = append(pubRaw, pub...)
	pubB64 := base64.StdEncoding.EncodeToString(pubRaw)

	payload := []byte("hello rustic archive")
	digest := blake2b.Sum512(payload)

	sig := ed25519.Sign(priv, digest[:])
	var sigRaw []byte
	sigRaw = append(sigRaw, []byte("ED")...)
	sigRaw = append(sigRaw, keyID...)
	sigRaw = append(sigRaw, sig...)

	trustedComment := "Signed by test"
	globalSig := ed25519.Sign(priv, append(append([]byte(nil), sig...), []byte(trustedComment)...))

	sigDoc := strings.Join([]string{
		"untrusted comment: test",
		base64.StdEncoding.EncodeToString(sigRaw),
		"trusted comment: " + trustedComment,
		base64.StdEncoding.EncodeToString(globalSig),
	}, "\n")

	if err := verifyMinisign(pubB64, digest[:], []byte(sigDoc)); err != nil {
		t.Fatalf("expected valid minisign signature to verify: %v", err)
	}

	// Tampered digest
	badDigest := digest
	badDigest[0] ^= 0xff
	if err := verifyMinisign(pubB64, badDigest[:], []byte(sigDoc)); err == nil {
		t.Fatalf("expected tampered digest to fail verification")
	}

	// Tampered trusted comment
	badCommentDoc := strings.Replace(sigDoc, trustedComment, "Signed by attacker", 1)
	if err := verifyMinisign(pubB64, digest[:], []byte(badCommentDoc)); err == nil {
		t.Fatalf("expected tampered trusted comment to fail verification")
	}

	// Wrong key ID
	badKeySigRaw := append([]byte(nil), sigRaw...)
	badKeySigRaw[2] ^= 0xff
	badKeyDoc := strings.Replace(sigDoc, base64.StdEncoding.EncodeToString(sigRaw), base64.StdEncoding.EncodeToString(badKeySigRaw), 1)
	if err := verifyMinisign(pubB64, digest[:], []byte(badKeyDoc)); err == nil {
		t.Fatalf("expected wrong key ID to fail verification")
	}
}

func TestRusticVersionRegex(t *testing.T) {
	cases := []struct {
		output string
		want   string
	}{
		{"rustic v0.12.0\n", "0.12.0"},
		{"rustic 0.12.0\n", "0.12.0"},
	}
	for _, tc := range cases {
		m := rusticVersionRe.FindStringSubmatch(tc.output)
		if len(m) < 2 || m[1] != tc.want {
			t.Errorf("rusticVersionRe on %q = %v, want %q", tc.output, m, tc.want)
		}
	}
}

func TestParseAndCompareSemVer(t *testing.T) {
	v011 := mustParseSemVer("0.11.3")
	v012 := mustParseSemVer("0.12.0")
	if compareSemVer(v011, v012) >= 0 {
		t.Fatalf("expected 0.11.3 < 0.12.0")
	}
	if compareSemVer(v012, v012) != 0 {
		t.Fatalf("expected 0.12.0 == 0.12.0")
	}
}

func TestFindOrInstallRusticBinary(t *testing.T) {
	if !autoInstallEnabled && env.RusticBinPath() == "" {
		if _, err := exec.LookPath("rustic"); err != nil {
			t.Skip("auto-install disabled by no_auto_install build tag and rustic is not in PATH")
		}
	}
	bin, err := FindOrInstallRusticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallRusticBinary() failed: %v", err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("rustic binary %q missing: %v", bin, err)
	}
	ver, err := getRusticVersion(bin)
	if err != nil {
		t.Fatalf("getRusticVersion(%q) failed: %v", bin, err)
	}
	if ver == "" {
		t.Fatalf("expected non-empty rustic version")
	}
	t.Logf("verified rustic binary at %s (version %s), default data dir %s", bin, ver, filepath.Join(env.DataDir(), rusticBinaryName()))
}
