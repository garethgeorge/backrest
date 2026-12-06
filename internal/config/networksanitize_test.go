package config

import (
	"errors"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestSanitizeForNetwork(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("nil config", func(t *testing.T) {
		if got := SanitizeForNetwork(nil); got != nil {
			t.Fatalf("SanitizeForNetwork(nil) = %v, want nil", got)
		}
	})

	t.Run("strips private and public keys while preserving keyid and seals user passwords", func(t *testing.T) {
		orig := &v1.Config{
			Multihost: &v1.Multihost{
				Identity: &v1.PrivateKey{
					Keyid:       id.Keyid,
					Ed25519Priv: id.Ed25519Priv,
					Ed25519Pub:  id.Ed25519Pub,
				},
			},
			Auth: &v1.Auth{
				Users: []*v1.User{
					{
						Name:     "user1",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "hashedpassword123"},
					},
					{
						Name:     "user2",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: ""},
					},
				},
			},
		}

		s1 := SanitizeForNetwork(orig)
		s2 := SanitizeForNetwork(orig)

		if s1.GetMultihost().GetIdentity().GetKeyid() != id.Keyid {
			t.Fatalf("Keyid lost: got %q", s1.GetMultihost().GetIdentity().GetKeyid())
		}
		if s1.GetMultihost().GetIdentity().GetEd25519Priv() != "" || s1.GetMultihost().GetIdentity().GetEd25519Pub() != "" {
			t.Fatalf("expected key material stripped, got %+v", s1.GetMultihost().GetIdentity())
		}

		pw1 := s1.GetAuth().GetUsers()[0].GetPasswordBcrypt()
		pw1Second := s2.GetAuth().GetUsers()[0].GetPasswordBcrypt()
		if !strings.HasPrefix(pw1, SealedSecretPrefix) {
			t.Fatalf("expected sealed secret prefix, got %q", pw1)
		}
		if strings.Contains(pw1, "hashedpassword123") {
			t.Fatal("sealed token leaked plaintext")
		}
		if pw1 == pw1Second {
			t.Fatal("expected distinct nonces across SanitizeForNetwork calls")
		}
		if gotEmpty := s1.GetAuth().GetUsers()[1].GetPasswordBcrypt(); gotEmpty != "" {
			t.Fatalf("expected empty password to remain empty, got %q", gotEmpty)
		}
	})

	t.Run("nil identity uses process fallback key and round-trips", func(t *testing.T) {
		orig := &v1.Config{
			Auth: &v1.Auth{
				Users: []*v1.User{
					{
						Name:     "ephemeral",
						Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "secret-hash"},
					},
				},
			},
		}
		sanitized := SanitizeForNetwork(orig)
		if !strings.HasPrefix(sanitized.GetAuth().GetUsers()[0].GetPasswordBcrypt(), SealedSecretPrefix) {
			t.Fatalf("expected sealed secret prefix with fallback key, got %q", sanitized.GetAuth().GetUsers()[0].GetPasswordBcrypt())
		}
		rehydrated, err := RehydrateNetworkSanitizedConfig(sanitized, nil)
		if err != nil {
			t.Fatalf("RehydrateNetworkSanitizedConfig(fallback) unexpected error: %v", err)
		}
		if diff := cmp.Diff(orig, rehydrated, protocmp.Transform()); diff != "" {
			t.Fatalf("roundtrip mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestRehydrateNetworkSanitizedConfig(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	baseOrig := &v1.Config{
		Multihost: &v1.Multihost{
			Identity: id,
		},
		Auth: &v1.Auth{
			Users: []*v1.User{
				{
					Name:     "user1",
					Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "original-hash-1"},
				},
				{
					Name:     "user2",
					Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "original-hash-2"},
				},
			},
		},
	}

	t.Run("round-trips stripped identity and sealed secrets across edits and reordering", func(t *testing.T) {
		sanitized := SanitizeForNetwork(baseOrig)
		// Simulate client editing user2 plaintext password, removing nothing, adding user3, and reordering users.
		u1 := sanitized.Auth.Users[0]
		u3 := &v1.User{
			Name:     "user3",
			Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "new-user-password"},
		}
		u2 := proto.Clone(sanitized.Auth.Users[1]).(*v1.User)
		u2.Password = &v1.User_PasswordBcrypt{PasswordBcrypt: "edited-plaintext-2"}
		sanitized.Auth.Users = []*v1.User{u2, u3, u1}

		rehydrated, err := RehydrateNetworkSanitizedConfig(sanitized, baseOrig)
		if err != nil {
			t.Fatalf("RehydrateNetworkSanitizedConfig error: %v", err)
		}

		want := &v1.Config{
			Multihost: &v1.Multihost{Identity: id},
			Auth: &v1.Auth{
				Users: []*v1.User{
					{Name: "user2", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "edited-plaintext-2"}},
					{Name: "user3", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "new-user-password"}},
					{Name: "user1", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "original-hash-1"}},
				},
			},
		}
		if diff := cmp.Diff(want, rehydrated, protocmp.Transform()); diff != "" {
			t.Fatalf("rehydrated mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("allows clearing a sealed password to empty string", func(t *testing.T) {
		sanitized := SanitizeForNetwork(baseOrig)
		sanitized.Auth.Users[0].Password = &v1.User_PasswordBcrypt{PasswordBcrypt: ""}

		rehydrated, err := RehydrateNetworkSanitizedConfig(sanitized, baseOrig)
		if err != nil {
			t.Fatalf("unexpected error clearing password: %v", err)
		}
		if got := rehydrated.Auth.Users[0].GetPasswordBcrypt(); got != "" {
			t.Fatalf("expected cleared password, got %q", got)
		}
		if got := rehydrated.Auth.Users[1].GetPasswordBcrypt(); got != "original-hash-2" {
			t.Fatalf("expected user2 password unsealed, got %q", got)
		}
	})

	t.Run("rejects tampered, malformed, re-keyed, or cross-entity sealed tokens", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(sanitized *v1.Config)
			full   *v1.Config
		}{
			{
				name: "corrupted payload after prefix",
				full: baseOrig,
				mutate: func(s *v1.Config) {
					s.Auth.Users[0].Password = &v1.User_PasswordBcrypt{
						PasswordBcrypt: SealedSecretPrefix + "not-valid-ciphertext",
					}
				},
			},
			{
				name: "tampered interior character in valid sealed token",
				full: baseOrig,
				mutate: func(s *v1.Config) {
					tok := s.Auth.Users[0].GetPasswordBcrypt()
					idx := len(SealedSecretPrefix) + 5
					flipped := byte('A')
					if tok[idx] == 'A' {
						flipped = 'B'
					}
					s.Auth.Users[0].Password = &v1.User_PasswordBcrypt{
						PasswordBcrypt: tok[:idx] + string(flipped) + tok[idx+1:],
					}
				},
			},
			{
				name: "non-canonical trailing bits in base64 sealed token",
				full: baseOrig,
				mutate: func(s *v1.Config) {
					tok := s.Auth.Users[0].GetPasswordBcrypt()
					last := tok[len(tok)-1]
					flipped := "A"
					if last == 'A' {
						flipped = "B"
					}
					s.Auth.Users[0].Password = &v1.User_PasswordBcrypt{
						PasswordBcrypt: tok[:len(tok)-1] + flipped,
					}
				},
			},
			{
				name: "wrong entity identity AAD (moved user1 token to user2)",
				full: baseOrig,
				mutate: func(s *v1.Config) {
					s.Auth.Users[1].Password = &v1.User_PasswordBcrypt{
						PasswordBcrypt: s.Auth.Users[0].GetPasswordBcrypt(),
					}
				},
			},
			{
				name: "renamed user without re-entering password",
				full: baseOrig,
				mutate: func(s *v1.Config) {
					s.Auth.Users[0].Name = "renamed-user1"
				},
			},
			{
				name: "wrong server identity key",
				full: &v1.Config{Multihost: &v1.Multihost{Identity: otherID}},
				mutate: func(s *v1.Config) {
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sanitized := SanitizeForNetwork(baseOrig)
				tc.mutate(sanitized)
				_, err := RehydrateNetworkSanitizedConfig(sanitized, tc.full)
				if !errors.Is(err, ErrInvalidSealedSecret) {
					t.Fatalf("expected ErrInvalidSealedSecret, got %v", err)
				}
			})
		}
	})
}

func TestUnsealMessageStandaloneEntity(t *testing.T) {
	id, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	full := &v1.Config{
		Multihost: &v1.Multihost{Identity: id},
		Auth: &v1.Auth{
			Users: []*v1.User{
				{Name: "alice", Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "alice-secret"}},
			},
		},
	}
	sanitized := SanitizeForNetwork(full)
	userCopy := proto.Clone(sanitized.Auth.Users[0]).(*v1.User)
	if err := UnsealMessage(userCopy, full); err != nil {
		t.Fatalf("UnsealMessage(User) unexpected error: %v", err)
	}
	if userCopy.GetPasswordBcrypt() != "alice-secret" {
		t.Fatalf("got %q, want alice-secret", userCopy.GetPasswordBcrypt())
	}

	userWrongName := proto.Clone(sanitized.Auth.Users[0]).(*v1.User)
	userWrongName.Name = "bob"
	if err := UnsealMessage(userWrongName, full); !errors.Is(err, ErrInvalidSealedSecret) {
		t.Fatalf("expected ErrInvalidSealedSecret on entity mismatch, got %v", err)
	}
}
