package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/env"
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

func TestCreateJWTSessionDuration(t *testing.T) {
	user := &v1.User{Name: "test"}
	key := []byte("key")
	a := NewAuthenticator(key, &config.MemoryStore{
		Config: &v1.Config{Auth: &v1.Auth{Users: []*v1.User{user}}},
	})

	tests := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"default", "", 7 * 24 * time.Hour},
		{"configured", "720h", 720 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(env.EnvVarAuthSessionDuration, tt.env)

			// The expiry is stored in whole seconds.
			before := time.Now().Truncate(time.Second)
			token, err := a.CreateJWT(user)
			after := time.Now()
			if err != nil {
				t.Fatalf("CreateJWT: %v", err)
			}
			if _, err := a.VerifyJWT(token); err != nil {
				t.Fatalf("VerifyJWT: %v", err)
			}

			claims := &jwt.RegisteredClaims{}
			if _, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return key, nil }); err != nil {
				t.Fatalf("parse token: %v", err)
			}
			expiry := claims.ExpiresAt.Time
			if expiry.Before(before.Add(tt.want)) || expiry.After(after.Add(tt.want)) {
				t.Errorf("token expires at %v, want %v after login", expiry, tt.want)
			}
		})
	}
}

func TestCreatePasswordRejectsEmpty(t *testing.T) {
	if _, err := CreatePassword(""); !errors.Is(err, ErrEmptyPassword) {
		t.Fatalf("CreatePassword(\"\") error = %v, want ErrEmptyPassword", err)
	}
}

func TestVerifyJWTRejectsUnexpectedAlg(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	a := NewAuthenticator(key, &config.MemoryStore{
		Config: &v1.Config{Auth: &v1.Auth{Users: []*v1.User{{Name: "alice"}}}},
	})
	tok := jwt.NewWithClaims(jwt.SigningMethodHS512, &jwt.RegisteredClaims{
		Subject:   "alice",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	})
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("SignedString: %v", err)
	}
	if _, err := a.VerifyJWT(signed); err == nil {
		t.Fatal("VerifyJWT accepted HS512 token, want error")
	}
}

func TestRequireAuthenticationBlocksUnauthedOptions(t *testing.T) {
	a := NewAuthenticator([]byte("0123456789abcdef0123456789abcdef"), &config.MemoryStore{
		Config: &v1.Config{Auth: &v1.Auth{Users: []*v1.User{{Name: "admin"}}}},
	})
	handler := RequireAuthentication(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }), a)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/metrics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthed OPTIONS: status=%d, want 401", rec.Code)
	}
}
