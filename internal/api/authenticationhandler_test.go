package api

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/auth"
	"github.com/garethgeorge/backrest/internal/config"
)

func TestAuthenticationHandler_HashPasswordGating(t *testing.T) {
	pw, err := auth.CreatePassword("adminpass")
	if err != nil {
		t.Fatal(err)
	}

	store := &config.MemoryStore{
		Config: &v1.Config{
			Auth: &v1.Auth{Disabled: true},
		},
	}
	authenticator := auth.NewAuthenticator([]byte("test-key"), store)
	handler := NewAuthenticationHandler(authenticator)

	// 1. Allowed when auth is disabled.
	if resp, err := handler.HashPassword(context.Background(), connect.NewRequest(&types.StringValue{Value: "p1"})); err != nil || resp.Msg.Value == "" {
		t.Fatalf("expected HashPassword to succeed when auth disabled, got resp=%v err=%v", resp, err)
	}

	// 2. Allowed during first-run setup (auth enabled, 0 users).
	store.Config.Auth.Disabled = false
	if resp, err := handler.HashPassword(context.Background(), connect.NewRequest(&types.StringValue{Value: "p2"})); err != nil || resp.Msg.Value == "" {
		t.Fatalf("expected HashPassword to succeed with 0 users, got resp=%v err=%v", resp, err)
	}

	// 3. Rejected when auth is enabled with users and caller is unauthenticated.
	adminUser := &v1.User{Name: "admin", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: pw}}
	store.Config.Auth.Users = []*v1.User{adminUser}
	if _, err := handler.HashPassword(context.Background(), connect.NewRequest(&types.StringValue{Value: "p3"})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("expected CodeUnauthenticated, got err=%v", err)
	}

	// 4. Allowed with a valid Bearer JWT.
	tok, err := authenticator.CreateJWT(adminUser)
	if err != nil {
		t.Fatal(err)
	}
	authedReq := connect.NewRequest(&types.StringValue{Value: "p4"})
	authedReq.Header().Set("Authorization", "Bearer "+tok)
	if resp, err := handler.HashPassword(context.Background(), authedReq); err != nil || resp.Msg.Value == "" {
		t.Fatalf("expected HashPassword to succeed with valid Bearer JWT, got resp=%v err=%v", resp, err)
	}
}
