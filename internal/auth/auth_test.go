package auth

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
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
