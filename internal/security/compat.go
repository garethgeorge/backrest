package security

import (
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/secret"
)

// CheckHardenedCompatibility evaluates whether cfg would operate cleanly under
// hardened without requiring overrides or denied features. Returns true and nil
// when compatible, or false alongside human-readable incompatibility reasons.
func CheckHardenedCompatibility(cfg *v1.Config, hardened *Policy) (bool, []string) {
	if cfg == nil || hardened == nil {
		return true, nil
	}

	var reasons []string
	checkSecretRefs := func(scope, val string) {
		for _, pathRef := range secret.ExtractFileReferences(val) {
			if err := hardened.CheckSecretFilePath(pathRef); err != nil {
				reasons = append(reasons, fmt.Sprintf("%s secret file reference: %v", scope, err))
			}
		}
	}

	checkHooks := func(scope string, hooks []*v1.Hook) {
		for idx, h := range hooks {
			if h == nil {
				continue
			}
			switch act := h.Action.(type) {
			case *v1.Hook_ActionCommand:
				if !hardened.Allows(CapCommandHooks) {
					reasons = append(reasons, fmt.Sprintf("%s hook[%d]: command hook requires %q", scope, idx, CapCommandHooks))
				}
				if act.ActionCommand != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionCommand.GetCommand())
				}
			case *v1.Hook_ActionDocker:
				if !hardened.Allows(CapDockerWrite) {
					reasons = append(reasons, fmt.Sprintf("%s hook[%d]: docker lifecycle hook requires %q", scope, idx, CapDockerWrite))
				}
			case *v1.Hook_ActionDiscord:
				if act.ActionDiscord != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionDiscord.GetWebhookUrl())
				}
			case *v1.Hook_ActionSlack:
				if act.ActionSlack != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionSlack.GetWebhookUrl())
				}
			case *v1.Hook_ActionWebhook:
				if act.ActionWebhook != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionWebhook.GetWebhookUrl())
				}
			case *v1.Hook_ActionGotify:
				if act.ActionGotify != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionGotify.GetToken())
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionGotify.GetBaseUrl())
				}
			case *v1.Hook_ActionShoutrrr:
				if act.ActionShoutrrr != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionShoutrrr.GetShoutrrrUrl())
				}
			case *v1.Hook_ActionHealthchecks:
				if act.ActionHealthchecks != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionHealthchecks.GetWebhookUrl())
				}
			case *v1.Hook_ActionTelegram:
				if act.ActionTelegram != nil {
					checkSecretRefs(fmt.Sprintf("%s hook[%d]", scope, idx), act.ActionTelegram.GetBotToken())
				}
			}
		}
	}

	for _, r := range cfg.GetRepos() {
		if r == nil {
			continue
		}
		scope := fmt.Sprintf("repo %q", r.GetId())
		if err := hardened.CheckRepo(r); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", scope, err))
		}
		checkSecretRefs(scope, r.GetUri())
		checkSecretRefs(scope, r.GetPassword())
		for _, e := range r.GetEnv() {
			checkSecretRefs(scope, e)
		}
		for _, f := range r.GetFlags() {
			checkSecretRefs(scope, f)
		}
		checkHooks(scope, r.GetHooks())
	}

	for _, pl := range cfg.GetPlans() {
		if pl == nil {
			continue
		}
		scope := fmt.Sprintf("plan %q", pl.GetId())
		if err := hardened.CheckPlan(pl); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", scope, err))
		}
		checkHooks(scope, pl.GetHooks())
	}

	for _, u := range cfg.GetAuth().GetUsers() {
		if u == nil {
			continue
		}
		if pw := u.GetPasswordBcrypt(); pw != "" {
			checkSecretRefs(fmt.Sprintf("user %q", u.GetName()), pw)
		}
	}
	if id := cfg.GetMultihost().GetIdentity(); id != nil {
		checkSecretRefs("multihost.identity", id.GetEd25519Priv())
	}

	return len(reasons) == 0, reasons
}
