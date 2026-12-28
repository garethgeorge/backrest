package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

type Authenticator struct {
	config config.ConfigStore
	key    []byte
}

func NewAuthenticator(key []byte, config config.ConfigStore) *Authenticator {
	return &Authenticator{
		config: config,
		key:    key,
	}
}

var ErrUserNotFound = errors.New("user not found")
var ErrInvalidPassword = errors.New("invalid password")
var ErrInvalidKey = errors.New("invalid key")

func (a *Authenticator) Login(username, password string) (*v1.User, error) {
	cfg, err := a.config.Get()
	if err != nil {
		return nil, fmt.Errorf("get config: %w", err)
	}
	auth := cfg.GetAuth()
	if auth == nil || auth.GetDisabled() {
		return nil, errors.New("authentication is disabled")
	}

	for _, user := range auth.GetUsers() {
		if user.Name != username {
			continue
		}

		expandedUser, err := config.ExpandSecrets(user)
		if err != nil {
			return nil, fmt.Errorf("expand password: %w", err)
		}
		if err := checkPassword(expandedUser, password); err != nil {
			return nil, err
		}

		return user, nil
	}

	return nil, ErrUserNotFound
}

type authClaims struct {
	jwt.RegisteredClaims
	PasswordHash string `json:"pwh,omitempty"`
}

func (a *Authenticator) passwordFingerprint(user *v1.User) (string, error) {
	expandedUser, err := config.ExpandSecrets(user)
	if err != nil {
		return "", fmt.Errorf("expand password: %w", err)
	}
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte("pwh:"))
	mac.Write([]byte(expandedUser.GetPasswordBcrypt()))
	return hex.EncodeToString(mac.Sum(nil)[:16]), nil
}

// IsSetupOrAuthenticated reports whether the caller is allowed to invoke
// authenticated setup endpoints (such as HashPassword): true when auth is
// disabled or has no configured users yet, or when headers carry valid Basic
// Auth or a valid Bearer JWT.
func (a *Authenticator) IsSetupOrAuthenticated(headers http.Header) (bool, error) {
	cfg, err := a.config.Get()
	if err != nil {
		return false, fmt.Errorf("get config: %w", err)
	}
	authCfg := cfg.GetAuth()
	if authCfg == nil || authCfg.GetDisabled() || len(authCfg.GetUsers()) == 0 {
		return true, nil
	}

	if headers != nil {
		req := &http.Request{Header: headers}
		if username, password, ok := req.BasicAuth(); ok {
			if _, err := a.Login(username, password); err == nil {
				return true, nil
			}
		}
		if token, err := ParseBearerToken(headers.Get("Authorization")); err == nil {
			if _, err := a.VerifyJWT(token); err == nil {
				return true, nil
			}
		}
	}
	return false, nil
}

func (a *Authenticator) VerifyJWT(token string) (*v1.User, error) {
	cfg, err := a.config.Get()
	if err != nil {
		return nil, fmt.Errorf("get config: %w", err)
	}
	authCfg := cfg.GetAuth()
	if authCfg == nil {
		return nil, fmt.Errorf("auth config not set")
	}

	var claims authClaims
	t, err := jwt.ParseWithClaims(token, &claims, func(t *jwt.Token) (interface{}, error) {
		return a.key, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))

	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	if !t.Valid {
		return nil, fmt.Errorf("invalid token")
	}

	subject, err := claims.GetSubject()
	if err != nil {
		return nil, fmt.Errorf("get subject: %w", err)
	}

	for _, user := range authCfg.GetUsers() {
		if user.Name == subject {
			expected, err := a.passwordFingerprint(user)
			if err != nil {
				return nil, fmt.Errorf("verify password binding: %w", err)
			}
			if claims.PasswordHash == "" || subtle.ConstantTimeCompare([]byte(claims.PasswordHash), []byte(expected)) != 1 {
				return nil, fmt.Errorf("invalid token: credentials changed")
			}
			return user, nil
		}
	}

	return nil, ErrUserNotFound
}

func (a *Authenticator) CreateJWT(user *v1.User) (string, error) {
	if user == nil {
		return "", errors.New("user is required")
	}
	pwh, err := a.passwordFingerprint(user)
	if err != nil {
		return "", fmt.Errorf("password fingerprint: %w", err)
	}

	claims := &authClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(7 * 24 * time.Hour)),
			Subject:   user.Name,
		},
		PasswordHash: pwh,
	}

	t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := t.SignedString(a.key)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}

	return s, nil
}

// checkPassword returns nil if the password is correct, or an error if it is not.
func checkPassword(user *v1.User, password string) error {
	switch pw := user.Password.(type) {
	case *v1.User_PasswordBcrypt:
		var pwHash []byte
		var err error
		if strings.HasPrefix(pw.PasswordBcrypt, "$2a$") || strings.HasPrefix(pw.PasswordBcrypt, "$2b$") || strings.HasPrefix(pw.PasswordBcrypt, "$2y$") {
			pwHash = []byte(pw.PasswordBcrypt)
		} else {
			pwHash, err = base64.StdEncoding.DecodeString(pw.PasswordBcrypt)
			if err != nil {
				return fmt.Errorf("decode password: %w", err)
			}
		}
		if err := bcrypt.CompareHashAndPassword(pwHash, []byte(password)); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidPassword, err)
		}
	default:
		return fmt.Errorf("unsupported password type: %T", pw)
	}
	return nil
}

func CreatePassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("generate password: %w", err)
	}
	return base64.StdEncoding.EncodeToString(hash), nil
}
