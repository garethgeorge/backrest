package migrations

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/secret"
)

func TestMigration007EscapeSecrets(t *testing.T) {
	cfg := &v1.Config{
		Version:  6,
		Instance: "test-${NOT_EXPANDED}",
		Auth: &v1.Auth{
			Users: []*v1.User{
				{
					Name:     "alice",
					Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "$2a$10$literal${bcrypt}"},
				},
				{
					Name:     "bob",
					Password: &v1.User_PasswordBcrypt{PasswordBcrypt: "$2b$10$normalhash"},
				},
			},
		},
		Multihost: &v1.Multihost{
			Identity: &v1.PrivateKey{
				Keyid:       "ed25519.test",
				Ed25519Priv: "literal-${PRIV_DATA}",
			},
		},
		Repos: []*v1.Repo{
			{
				Id:       "repo1",
				Uri:      "s3:https://host/${BUCKET}/sub-${file:/etc/passwd}-${unclosed",
				Password: "pw-${LITERAL}-$${KEEP_DOLLARS}-$$${MORE}-$bare",
				Env: []string{
					"AWS_ACCESS_KEY_ID=${MY_AWS_KEY}",
					"LITERAL_EMPTY=${}",
					"LITERAL_FILE=${file:/tmp/foo}",
					"NESTED=${a${b}",
					"UNCLOSED=${oops",
					"LITERAL_DOLLAR_BEFORE_VAR=$${MY_AWS_KEY}",
					"TWO_DOLLARS_BEFORE_VAR=$$${MY_AWS_KEY}",
					"ESCAPED_FILE_WITH_DOLLARS=$${file:/tmp/foo}",
				},
				Flags: []string{
					"--tag=${TAG_VAL}",
					"--weird=${file:/var/secret}",
					"--space=${a b}",
				},
				Hooks: []*v1.Hook{
					{
						Action: &v1.Hook_ActionDiscord{
							ActionDiscord: &v1.Hook_Discord{
								WebhookUrl: "https://discord.com/api/${TOKEN}",
								Template:   "backup ${NOT_AN_EXPAND_FIELD}",
							},
						},
					},
					{
						Action: &v1.Hook_ActionGotify{
							ActionGotify: &v1.Hook_Gotify{
								BaseUrl: "https://gotify/${NOT_EXPANDED}",
								Token:   "tok-${LITERAL}",
							},
						},
					},
					{
						Action: &v1.Hook_ActionSlack{
							ActionSlack: &v1.Hook_Slack{
								WebhookUrl: "https://slack/${TOKEN}",
							},
						},
					},
					{
						Action: &v1.Hook_ActionShoutrrr{
							ActionShoutrrr: &v1.Hook_Shoutrrr{
								ShoutrrrUrl: "generic://host/${TOKEN}",
							},
						},
					},
					{
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: "https://hc-ping.com/${UUID}",
							},
						},
					},
					{
						Action: &v1.Hook_ActionTelegram{
							ActionTelegram: &v1.Hook_Telegram{
								BotToken: "123:${BOT_SECRET}",
							},
						},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "plan1",
				Repo: "repo1",
				Hooks: []*v1.Hook{
					{
						Action: &v1.Hook_ActionWebhook{
							ActionWebhook: &v1.Hook_Webhook{
								WebhookUrl: "https://example.com/${HOOK_KEY}",
							},
						},
					},
				},
			},
		},
	}

	if err := ApplyMigrations(cfg); err != nil {
		t.Fatalf("ApplyMigrations error: %v", err)
	}
	if cfg.Version != CurrentVersion {
		t.Fatalf("Version = %d, want %d", cfg.Version, CurrentVersion)
	}

	// Non-annotated fields must not be modified.
	if cfg.Instance != "test-${NOT_EXPANDED}" {
		t.Errorf("Instance modified: %q", cfg.Instance)
	}
	if cfg.Repos[0].Hooks[0].GetActionDiscord().Template != "backup ${NOT_AN_EXPAND_FIELD}" {
		t.Errorf("Hook template modified: %q", cfg.Repos[0].Hooks[0].GetActionDiscord().Template)
	}
	if cfg.Repos[0].Hooks[1].GetActionGotify().BaseUrl != "https://gotify/${NOT_EXPANDED}" {
		t.Errorf("Gotify BaseUrl modified: %q", cfg.Repos[0].Hooks[1].GetActionGotify().BaseUrl)
	}

	// Normal bcrypt without ${ stays identical.
	if got := cfg.Auth.Users[1].GetPasswordBcrypt(); got != "$2b$10$normalhash" {
		t.Errorf("normal bcrypt modified: %q", got)
	}

	// Newly expanded fields must round-trip identically through secret.Expand and pass ValidateSyntax.
	newFieldChecks := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "user bcrypt with ${}",
			got:  cfg.Auth.Users[0].GetPasswordBcrypt(),
			want: "$2a$10$literal${bcrypt}",
		},
		{
			name: "private key with ${}",
			got:  cfg.Multihost.Identity.Ed25519Priv,
			want: "literal-${PRIV_DATA}",
		},
		{
			name: "repo password round-trip",
			got:  cfg.Repos[0].Password,
			want: "pw-${LITERAL}-$${KEEP_DOLLARS}-$$${MORE}-$bare",
		},
		{
			name: "discord webhook",
			got:  cfg.Repos[0].Hooks[0].GetActionDiscord().WebhookUrl,
			want: "https://discord.com/api/${TOKEN}",
		},
		{
			name: "gotify token",
			got:  cfg.Repos[0].Hooks[1].GetActionGotify().Token,
			want: "tok-${LITERAL}",
		},
		{
			name: "slack webhook",
			got:  cfg.Repos[0].Hooks[2].GetActionSlack().WebhookUrl,
			want: "https://slack/${TOKEN}",
		},
		{
			name: "shoutrrr url",
			got:  cfg.Repos[0].Hooks[3].GetActionShoutrrr().ShoutrrrUrl,
			want: "generic://host/${TOKEN}",
		},
		{
			name: "healthchecks url",
			got:  cfg.Repos[0].Hooks[4].GetActionHealthchecks().WebhookUrl,
			want: "https://hc-ping.com/${UUID}",
		},
		{
			name: "telegram bot token",
			got:  cfg.Repos[0].Hooks[5].GetActionTelegram().BotToken,
			want: "123:${BOT_SECRET}",
		},
		{
			name: "plan webhook url",
			got:  cfg.Plans[0].Hooks[0].GetActionWebhook().WebhookUrl,
			want: "https://example.com/${HOOK_KEY}",
		},
	}

	for _, tc := range newFieldChecks {
		if err := secret.ValidateSyntax(tc.got, false); err != nil {
			t.Errorf("%s ValidateSyntax(%q) error: %v", tc.name, tc.got, err)
		}
		expanded, err := secret.Expand(tc.got)
		if err != nil {
			t.Errorf("%s Expand(%q) error: %v", tc.name, tc.got, err)
		} else if expanded != tc.want {
			t.Errorf("%s Expand(%q) = %q, want %q", tc.name, tc.got, expanded, tc.want)
		}
	}

	// Legacy fields preserve ${VAR} while escaping ${file:...}, ${}, unclosed ${, nested $/brace.
	t.Setenv("BUCKET", "mybucket")
	t.Setenv("MY_AWS_KEY", "AKIA123")
	t.Setenv("TAG_VAL", "prod")
	t.Setenv("b", "BVAL")

	legacyChecks := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "repo uri",
			got:  cfg.Repos[0].Uri,
			want: "s3:https://host/mybucket/sub-${file:/etc/passwd}-${unclosed",
		},
		{
			name: "repo env[0] preserves ${VAR}",
			got:  cfg.Repos[0].Env[0],
			want: "AWS_ACCESS_KEY_ID=AKIA123",
		},
		{
			name: "repo env[1] escapes ${}",
			got:  cfg.Repos[0].Env[1],
			want: "LITERAL_EMPTY=${}",
		},
		{
			name: "repo env[2] escapes ${file:...}",
			got:  cfg.Repos[0].Env[2],
			want: "LITERAL_FILE=${file:/tmp/foo}",
		},
		{
			name: "repo env[3] nested",
			got:  cfg.Repos[0].Env[3],
			want: "NESTED=${aBVAL",
		},
		{
			name: "repo env[4] unclosed",
			got:  cfg.Repos[0].Env[4],
			want: "UNCLOSED=${oops",
		},
		{
			name: "repo env[5] preserves literal dollar before ${VAR}",
			got:  cfg.Repos[0].Env[5],
			want: "LITERAL_DOLLAR_BEFORE_VAR=$AKIA123",
		},
		{
			name: "repo env[6] preserves two literal dollars before ${VAR}",
			got:  cfg.Repos[0].Env[6],
			want: "TWO_DOLLARS_BEFORE_VAR=$$AKIA123",
		},
		{
			name: "repo env[7] escapes $${file:...}",
			got:  cfg.Repos[0].Env[7],
			want: "ESCAPED_FILE_WITH_DOLLARS=$${file:/tmp/foo}",
		},
		{
			name: "repo flags[0] preserves ${VAR}",
			got:  cfg.Repos[0].Flags[0],
			want: "--tag=prod",
		},
		{
			name: "repo flags[1] escapes ${file:...}",
			got:  cfg.Repos[0].Flags[1],
			want: "--weird=${file:/var/secret}",
		},
		{
			name: "repo flags[2] escapes non-identifier ${a b}",
			got:  cfg.Repos[0].Flags[2],
			want: "--space=${a b}",
		},
	}

	for _, tc := range legacyChecks {
		if err := secret.ValidateSyntax(tc.got, false); err != nil {
			t.Errorf("%s ValidateSyntax(%q) error: %v", tc.name, tc.got, err)
		}
		expanded, err := secret.Expand(tc.got)
		if err != nil {
			t.Errorf("%s Expand(%q) error: %v", tc.name, tc.got, err)
		} else if expanded != tc.want {
			t.Errorf("%s Expand(%q) = %q, want %q", tc.name, tc.got, expanded, tc.want)
		}
	}
}
