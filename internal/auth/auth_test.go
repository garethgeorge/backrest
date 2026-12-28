package auth

import (
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

func TestLogin(t *testing.T) {
	pass := makePass(t, "testPass")
	pass2 := makePass(t, "testPass2")

	config := &config.MemoryStore{
		Config: &v1.Config{
			Auth: &v1.Auth{
				Users: []*v1.User{
					{
						Name: "test",
						Password: &v1.User_PasswordBcrypt{
							PasswordBcrypt: pass,
						},
					},
					{
						Name: "anotheruser",
						Password: &v1.User_PasswordBcrypt{
							PasswordBcrypt: pass2,
						},
					},
				},
			},
		},
	}

	auth := NewAuthenticator([]byte("key"), config)

	tests := []struct {
		name     string
		username string
		password string
		wantErr  error
	}{
		{"user 1 valid password", "test", "testPass", nil},
		{"user 2 valid password", "anotheruser", "testPass2", nil},
		{"user 1 wrong password", "test", "wrongPass", ErrInvalidPassword},
		{"invalid user", "nonexistent", "testPass", ErrUserNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			user, err := auth.Login(test.username, test.password)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("Expected error %v, got %v", test.wantErr, err)
			}
			if err == nil && user.Name != test.username {
				t.Fatalf("Expected user name to be '%s', got '%s'", test.username, user.Name)
			}
		})
	}
}

func makePass(t *testing.T, pass string) string {
	p, err := CreatePassword(pass)
	if err != nil {
		t.Fatalf("Error creating password: %v", err)
	}
	return p
}

func TestLoginRawBcryptAndSecretExpansion(t *testing.T) {
	rawHashBytes, err := bcrypt.GenerateFromPassword([]byte("secret-pw"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("GenerateFromPassword: %v", err)
	}
	rawHash := string(rawHashBytes)
	base64Hash := makePass(t, "base64-pw")

	pwFile := filepath.Join(t.TempDir(), "admin.bcrypt")
	if err := os.WriteFile(pwFile, []byte(rawHash+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKREST_TEST_BCRYPT", base64Hash)

	cfg := &config.MemoryStore{
		Config: &v1.Config{
			Auth: &v1.Auth{
				Users: []*v1.User{
					{
						Name:     "rawuser",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: rawHash},
					},
					{
						Name:     "envuser",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "${BACKREST_TEST_BCRYPT}"},
					},
					{
						Name:     "fileuser",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "${file:" + pwFile + "}"},
					},
				},
			},
		},
	}

	a := NewAuthenticator([]byte("key"), cfg)
	if u, err := a.Login("rawuser", "secret-pw"); err != nil || u.Name != "rawuser" {
		t.Fatalf("rawuser valid login: user=%v err=%v", u, err)
	}
	if _, err := a.Login("rawuser", "wrong"); !errors.Is(err, ErrInvalidPassword) {
		t.Fatalf("rawuser wrong password: want ErrInvalidPassword, got %v", err)
	}
	if u, err := a.Login("envuser", "base64-pw"); err != nil || u.Name != "envuser" {
		t.Fatalf("envuser valid login: user=%v err=%v", u, err)
	}
	if u, err := a.Login("fileuser", "secret-pw"); err != nil || u.Name != "fileuser" {
		t.Fatalf("fileuser valid login: user=%v err=%v", u, err)
	}
}

func TestJWT_PasswordBindingAndAlgorithmPinning(t *testing.T) {
	pw1 := makePass(t, "pw1")
	pw2 := makePass(t, "pw2")

	pwFile := filepath.Join(t.TempDir(), "user.bcrypt")
	if err := os.WriteFile(pwFile, []byte(pw1+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	store := &config.MemoryStore{
		Config: &v1.Config{
			Auth: &v1.Auth{
				Users: []*v1.User{
					{
						Name:     "alice",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: pw1},
					},
					{
						Name:     "filealice",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "${file:" + pwFile + "}"},
					},
				},
			},
		},
	}

	key := []byte("super-secret-signing-key")
	a := NewAuthenticator(key, store)

	// Valid round-trip
	tok, err := a.CreateJWT(store.Config.Auth.Users[0])
	if err != nil {
		t.Fatalf("CreateJWT(alice): %v", err)
	}
	u, err := a.VerifyJWT(tok)
	if err != nil || u.Name != "alice" {
		t.Fatalf("VerifyJWT(alice) = %v, %v", u, err)
	}

	// Changing inline PasswordBcrypt invalidates existing JWT
	store.Config.Auth.Users[0].Password = &v1.User_PasswordBcrypt{PasswordBcrypt: pw2}
	if _, err := a.VerifyJWT(tok); err == nil {
		t.Fatal("expected VerifyJWT to fail after inline password change")
	}

	// Changing ${file:...} secret invalidates existing JWT
	fileTok, err := a.CreateJWT(store.Config.Auth.Users[1])
	if err != nil {
		t.Fatalf("CreateJWT(filealice): %v", err)
	}
	if u, err := a.VerifyJWT(fileTok); err != nil || u.Name != "filealice" {
		t.Fatalf("VerifyJWT(filealice) = %v, %v", u, err)
	}
	if err := os.WriteFile(pwFile, []byte(pw2+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.VerifyJWT(fileTok); err == nil {
		t.Fatal("expected VerifyJWT to fail after ${file:...} secret change")
	}

	// Reject HS512 even when signed with the exact same key & pwh
	pwh, err := a.passwordFingerprint(store.Config.Auth.Users[0])
	if err != nil {
		t.Fatal(err)
	}
	hs512Tok, err := jwt.NewWithClaims(jwt.SigningMethodHS512, &authClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			Subject:   "alice",
		},
		PasswordHash: pwh,
	}).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.VerifyJWT(hs512Tok); err == nil {
		t.Fatal("expected VerifyJWT to reject HS512 token")
	}

	// Reject legacy HS256 token missing pwh claim
	noPwhTok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		Subject:   "alice",
	}).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.VerifyJWT(noPwhTok); err == nil {
		t.Fatal("expected VerifyJWT to reject token without pwh claim")
	}
}

func TestIsSetupOrAuthenticated(t *testing.T) {
	pw := makePass(t, "secret123")
	store := &config.MemoryStore{
		Config: &v1.Config{
			Auth: &v1.Auth{Disabled: true},
		},
	}
	a := NewAuthenticator([]byte("signing-key"), store)

	// Auth disabled -> allowed
	if ok, err := a.IsSetupOrAuthenticated(nil); err != nil || !ok {
		t.Fatalf("disabled auth: ok=%v err=%v", ok, err)
	}

	// Auth enabled, 0 users -> allowed (first-run setup)
	store.Config.Auth.Disabled = false
	if ok, err := a.IsSetupOrAuthenticated(nil); err != nil || !ok {
		t.Fatalf("0 users: ok=%v err=%v", ok, err)
	}

	// Auth enabled with user -> unauthenticated rejected
	user := &v1.User{Name: "admin", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: pw}}
	store.Config.Auth.Users = []*v1.User{user}
	if ok, err := a.IsSetupOrAuthenticated(nil); err != nil || ok {
		t.Fatalf("unauthenticated with users: ok=%v err=%v", ok, err)
	}

	// Valid Bearer JWT -> allowed
	tok, err := a.CreateJWT(user)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok)
	if ok, err := a.IsSetupOrAuthenticated(h); err != nil || !ok {
		t.Fatalf("valid Bearer JWT: ok=%v err=%v", ok, err)
	}

	// Valid Basic Auth -> allowed; wrong Basic Auth -> rejected
	hBasic := http.Header{}
	hBasic.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("admin:secret123")))
	if ok, err := a.IsSetupOrAuthenticated(hBasic); err != nil || !ok {
		t.Fatalf("valid Basic Auth: ok=%v err=%v", ok, err)
	}
	hBadBasic := http.Header{}
	hBadBasic.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("admin:wrong")))
	if ok, err := a.IsSetupOrAuthenticated(hBadBasic); err != nil || ok {
		t.Fatalf("invalid Basic Auth: ok=%v err=%v", ok, err)
	}
}
