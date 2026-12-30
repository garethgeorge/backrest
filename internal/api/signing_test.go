package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
)

func TestDownloadToken(t *testing.T) {
	payload := DownloadTokenPayload{
		OpID:     12345,
		Type:     "snapshot",
		FilePath: "/path/to/file",
	}

	token, err := signDownloadToken(payload)
	assert.NoError(t, err)
	assert.NotEmpty(t, token)

	verified, err := verifyDownloadToken(token)
	assert.NoError(t, err)
	assert.Equal(t, payload.OpID, verified.OpID)
	assert.Equal(t, payload.Type, verified.Type)
	assert.Equal(t, payload.FilePath, verified.FilePath)
}

func TestVerifyInvalidToken(t *testing.T) {
	_, err := verifyDownloadToken("invalid.token.here")
	assert.Error(t, err)
}

func TestVerifyDownloadTokenRejectsUnexpectedAlg(t *testing.T) {
	raw, err := json.Marshal(DownloadTokenPayload{OpID: 1, Type: "snapshot", FilePath: "/a"})
	assert.NoError(t, err)

	tok := jwt.NewWithClaims(jwt.SigningMethodHS512, jwt.RegisteredClaims{
		Subject:   string(raw),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	})
	signed, err := tok.SignedString(secret)
	assert.NoError(t, err)

	_, err = verifyDownloadToken(signed)
	assert.Error(t, err)
}
