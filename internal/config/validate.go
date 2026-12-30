package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/api/syncapi/permissions"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/internal/secret"
	"github.com/hashicorp/go-multierror"
	"go.uber.org/zap"
)

const MaxDescriptionLength = 1024

func ValidateConfig(c *v1.Config) error {
	var err error

	if e := validationutil.ValidateInstanceID(c.Instance, validationutil.IDMaxLen); e != nil {
		if errors.Is(e, validationutil.ErrEmpty) {
			zap.L().Warn("ACTION REQUIRED: instance ID is empty, will be required in a future update. Please open the backrest UI to set a unique instance ID. Until fixed this warning (and related errors) will print periodically.")
		} else {
			err = multierror.Append(err, fmt.Errorf("instance ID %q invalid: %w", c.Instance, e))
		}
	}

	if e := validateAuth(c.Auth); e != nil {
		err = multierror.Append(err, fmt.Errorf("auth: %w", e))
	}

	// Remove orphaned remote repos and plans before validating them.
	cleanupOrphanedRemoteReposAndPlans(c)

	repos := make(map[string]*v1.Repo)
	if c.Repos != nil {
		for _, repo := range c.Repos {
			if e := validateRepo(repo); e != nil {
				err = multierror.Append(err, fmt.Errorf("repo %s: %w", repo.GetId(), e))
			}
			if _, ok := repos[repo.Id]; ok {
				err = multierror.Append(err, fmt.Errorf("repo %s: duplicate id", repo.GetId()))
			}
			repos[repo.Id] = repo
		}
		slices.SortFunc(c.Repos, func(a, b *v1.Repo) int {
			if a.Id < b.Id {
				return -1
			}
			return 1
		})
	}

	if c.Plans != nil {
		plans := make(map[string]*v1.Plan)
		for _, plan := range c.Plans {
			if _, ok := plans[plan.Id]; ok {
				err = multierror.Append(err, fmt.Errorf("plan %s: duplicate id", plan.GetId()))
			}
			plans[plan.Id] = plan
			if e := validatePlan(plan, repos); e != nil {
				err = multierror.Append(err, fmt.Errorf("plan %s: %w", plan.GetId(), e))
			}
		}
		slices.SortFunc(c.Plans, func(a, b *v1.Plan) int {
			if a.Id < b.Id {
				return -1
			}
			return 1
		})
	}

	if e := validateMultihost(c); e != nil {
		err = multierror.Append(err, fmt.Errorf("multihost: %w", e))
	}

	if e := ValidateSecretExpressions(c, false); e != nil {
		err = multierror.Append(err, e)
	}

	return err
}

func validateRepo(repo *v1.Repo) error {
	var err error

	if e := validationutil.ValidateID(repo.Id, 0); e != nil {
		err = multierror.Append(err, fmt.Errorf("id %q invalid: %w", repo.Id, e))
	}

	if repo.Guid != "" && len(repo.Guid) != 64 { // 64 bits in hex
		err = multierror.Append(err, fmt.Errorf("guid %q invalid: must be 64 characters", repo.Guid))
	}

	if repo.Uri == "" {
		err = multierror.Append(err, errors.New("uri is required"))
	}

	if utf8.RuneCountInString(repo.Description) > MaxDescriptionLength {
		err = multierror.Append(err, fmt.Errorf("description exceeds maximum length of %d characters", MaxDescriptionLength))
	}

	if _, ok := v1.Repo_Engine_name[int32(repo.Engine)]; !ok {
		err = multierror.Append(err, fmt.Errorf("unknown engine %v", repo.Engine))
	}

	if repo.PrunePolicy.GetSchedule() != nil {
		if e := protoutil.ValidateSchedule(repo.PrunePolicy.GetSchedule()); e != nil {
			err = multierror.Append(err, fmt.Errorf("prune policy schedule: %w", e))
		}
	}
	if p := repo.PrunePolicy.GetMaxUnusedPercent(); !(p >= 0 && p <= 100) {
		err = multierror.Append(err, fmt.Errorf("prune policy max_unused_percent %v must be between 0 and 100", p))
	}

	if repo.CheckPolicy.GetSchedule() != nil {
		if e := protoutil.ValidateSchedule(repo.CheckPolicy.GetSchedule()); e != nil {
			err = multierror.Append(err, fmt.Errorf("check policy schedule: %w", e))
		}
	}
	if m, ok := repo.CheckPolicy.GetMode().(*v1.CheckPolicy_ReadDataSubsetPercent); ok && !(m.ReadDataSubsetPercent >= 0 && m.ReadDataSubsetPercent <= 100) {
		err = multierror.Append(err, fmt.Errorf("check policy read_data_subset_percent %v must be between 0 and 100", m.ReadDataSubsetPercent))
	}

	if repo.ForgetPolicy != nil {
		schedule := repo.ForgetPolicy.GetSchedule()
		if schedule != nil {
			if e := protoutil.ValidateSchedule(schedule); e != nil {
				err = multierror.Append(err, fmt.Errorf("forget policy schedule: %w", e))
			}
		}
		// Only require retention when the schedule is actually active.
		if protoutil.ScheduleEnabled(schedule) {
			if repo.ForgetPolicy.GetRetention() == nil {
				err = multierror.Append(err, errors.New("forget policy must specify a retention policy"))
			} else if e := protoutil.ValidateRetentionPolicy(repo.ForgetPolicy.GetRetention()); e != nil {
				err = multierror.Append(err, fmt.Errorf("forget policy: %w", e))
			}
		}
	}

	for _, env := range repo.Env {
		key, _, ok := strings.Cut(env, "=")
		if !ok || strings.TrimSpace(key) == "" {
			err = multierror.Append(err, fmt.Errorf("invalid env var %s, must take format KEY=VALUE", env))
		}
	}

	if e := validateHooks(repo.Hooks); e != nil {
		err = multierror.Append(err, fmt.Errorf("hooks: %w", e))
	}

	slices.Sort(repo.Env)

	return err
}

func normalizeDockerContainerName(raw string) (string, error) {
	name := strings.TrimLeft(strings.TrimSpace(raw), "/")
	if name == "" {
		return "", errors.New("container_name is required")
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\ \t\r\n") {
		return "", fmt.Errorf("invalid docker container name %q", raw)
	}
	return name, nil
}

func cleanNonEmptySortedStrings(items []string, field string) ([]string, error) {
	if len(items) == 0 {
		return items, nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for i, s := range items {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil, fmt.Errorf("%s[%d] must not be empty", field, i)
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	slices.Sort(out)
	return out, nil
}

func validateHooks(hooks []*v1.Hook) error {
	var err error
	for i, h := range hooks {
		d := h.GetActionDocker()
		if d == nil {
			continue
		}
		if d.Action == v1.Hook_Docker_ACTION_UNKNOWN {
			err = multierror.Append(err, fmt.Errorf("hooks[%d].action_docker.action is required", i))
		} else if _, ok := v1.Hook_Docker_Action_name[int32(d.Action)]; !ok {
			err = multierror.Append(err, fmt.Errorf("hooks[%d].action_docker.action: unknown action %v", i, d.Action))
		}
		if d.StopTimeoutSeconds < 0 {
			err = multierror.Append(err, fmt.Errorf("hooks[%d].action_docker.stop_timeout_seconds must be >= 0", i))
		}
		if len(d.Containers) > 0 {
			seen := make(map[string]struct{}, len(d.Containers))
			normalized := make([]string, 0, len(d.Containers))
			for j, raw := range d.Containers {
				name, nameErr := normalizeDockerContainerName(raw)
				if nameErr != nil {
					err = multierror.Append(err, fmt.Errorf("hooks[%d].action_docker.containers[%d]: %w", i, j, nameErr))
					continue
				}
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					normalized = append(normalized, name)
				}
			}
			d.Containers = normalized
		}
	}
	return err
}

func validatePlan(plan *v1.Plan, repos map[string]*v1.Repo) error {
	var err error
	if e := validationutil.ValidateID(plan.Id, 0); e != nil {
		err = multierror.Append(err, fmt.Errorf("id %q invalid: %w", plan.Id, e))
	} else if plan.Id == "." || plan.Id == ".." || strings.ContainsAny(plan.Id, "/\\") {
		err = multierror.Append(err, fmt.Errorf("id %q invalid: must not contain path separators or traversal segments", plan.Id))
	}

	if utf8.RuneCountInString(plan.Description) > MaxDescriptionLength {
		err = multierror.Append(err, fmt.Errorf("description exceeds maximum length of %d characters", MaxDescriptionLength))
	}

	if plan.Schedule != nil {
		if e := protoutil.ValidateSchedule(plan.Schedule); e != nil {
			err = multierror.Append(err, fmt.Errorf("backup schedule: %w", e))
		}
	}

	if len(plan.Paths) == 0 && len(plan.BackupFlags) == 0 && plan.GetDocker() == nil {
		err = multierror.Append(err, fmt.Errorf("at least one path is required (unless backup_flags supplies paths, e.g. --files-from or --stdin-from-command)"))
	}
	for idx, p := range plan.Paths {
		if p == "" {
			err = multierror.Append(err, fmt.Errorf("path[%d] cannot be empty", idx))
		}
	}

	if d := plan.GetDocker(); d != nil {
		if len(d.Containers) == 0 {
			err = multierror.Append(err, errors.New("docker.containers must not be empty"))
		}
		seenContainers := make(map[string]struct{}, len(d.Containers))
		for i, target := range d.Containers {
			if target == nil {
				err = multierror.Append(err, fmt.Errorf("docker.containers[%d] must not be null", i))
				continue
			}
			name, nameErr := normalizeDockerContainerName(target.ContainerName)
			if nameErr != nil {
				err = multierror.Append(err, fmt.Errorf("docker.containers[%d]: %w", i, nameErr))
			} else {
				target.ContainerName = name
				if _, dup := seenContainers[name]; dup {
					err = multierror.Append(err, fmt.Errorf("duplicate docker container %q", name))
				}
				seenContainers[name] = struct{}{}
			}
			if !target.AutoSyncMounts && len(target.MountDestinations) == 0 {
				err = multierror.Append(err, fmt.Errorf("docker.containers[%s]: at least one mount destination is required when auto_sync_mounts is disabled", name))
			}
			var listErr error
			if target.MountDestinations, listErr = cleanNonEmptySortedStrings(target.MountDestinations, fmt.Sprintf("docker.containers[%s].mount_destinations", name)); listErr != nil {
				err = multierror.Append(err, listErr)
			}
			if target.ExcludedMountDestinations, listErr = cleanNonEmptySortedStrings(target.ExcludedMountDestinations, fmt.Sprintf("docker.containers[%s].excluded_mount_destinations", name)); listErr != nil {
				err = multierror.Append(err, listErr)
			}
			if target.CachedDirectPaths, listErr = cleanNonEmptySortedStrings(target.CachedDirectPaths, fmt.Sprintf("docker.containers[%s].cached_direct_paths", name)); listErr != nil {
				err = multierror.Append(err, listErr)
			}
		}
		slices.SortFunc(d.Containers, func(a, b *v1.DockerContainerTarget) int {
			if a == nil && b == nil {
				return 0
			}
			if a == nil {
				return -1
			}
			if b == nil {
				return 1
			}
			return strings.Compare(a.ContainerName, b.ContainerName)
		})
	}

	if e := validateHooks(plan.Hooks); e != nil {
		err = multierror.Append(err, fmt.Errorf("hooks: %w", e))
	}

	if plan.Repo == "" {
		err = multierror.Append(err, fmt.Errorf("repo is required"))
	}

	if _, ok := repos[plan.Repo]; !ok {
		err = multierror.Append(err, fmt.Errorf("repo %q not found", plan.Repo))
	}

	if plan.Retention != nil {
		if e := protoutil.ValidateRetentionPolicy(plan.Retention); e != nil {
			err = multierror.Append(err, fmt.Errorf("retention: %w", e))
		}
	}

	slices.Sort(plan.Paths)

	return err
}

func validateAuth(auth *v1.Auth) error {
	if auth == nil || auth.Disabled {
		return nil
	}

	if len(auth.Users) == 0 {
		return errors.New("auth enabled but no users")
	}

	seen := make(map[string]struct{}, len(auth.Users))
	for _, user := range auth.Users {
		if e := validationutil.ValidateID(user.Name, 0); e != nil {
			return fmt.Errorf("user %q: %w", user.Name, e)
		}
		if _, dup := seen[user.Name]; dup {
			return fmt.Errorf("user %q: duplicate name", user.Name)
		}
		seen[user.Name] = struct{}{}
		if user.GetPasswordBcrypt() == "" {
			return fmt.Errorf("user %q: password is required", user.Name)
		}
	}

	return nil
}

func validateMultihost(config *v1.Config) (err error) {
	multihost := config.GetMultihost()
	if multihost == nil {
		return
	}

	identity := multihost.GetIdentity()
	if identity == nil || strings.TrimSpace(identity.GetEd25519Priv()) == "" {
		return errors.New("identity ed25519priv is required")
	}
	if e := secret.ValidateSyntax(identity.GetEd25519Priv(), false); e != nil {
		return fmt.Errorf("identity ed25519priv: %w", e)
	}

	var localKeyID string
	if secret.HasReferences(identity.GetEd25519Priv()) {
		if identity.GetEd25519Pub() != "" {
			derivedKeyID, e := cryptoutil.DeriveKeyID(identity.GetEd25519Pub())
			if e != nil {
				return fmt.Errorf("verify public key: %w", e)
			}
			if identity.GetKeyid() != "" && identity.GetKeyid() != derivedKeyID {
				return fmt.Errorf("public key_id provided does not match the derived key: %s != %s", derivedKeyID, identity.GetKeyid())
			}
			localKeyID = derivedKeyID
		} else if identity.GetKeyid() != "" {
			if !strings.HasPrefix(identity.GetKeyid(), "ed25519.") || len(identity.GetKeyid()) <= len("ed25519.") {
				return fmt.Errorf("identity keyId %q must have format ed25519.<base64url>", identity.GetKeyid())
			}
			localKeyID = identity.GetKeyid()
		}
	} else {
		pk, e := ResolvePrivateKey(identity)
		if e != nil {
			return fmt.Errorf("verify private key: %w", e)
		}
		localKeyID = pk.KeyID()
	}

	seenInstanceIDs := make(map[string]struct{})
	seenInstanceIDs[config.Instance] = struct{}{}
	assertInstanceIDNew := func(id string) error {
		if _, ok := seenInstanceIDs[id]; ok {
			return fmt.Errorf("instance ID %q is already used by another peer, an instance ID can only appear once as either a known host OR authorized client of the instance", id)
		}
		seenInstanceIDs[id] = struct{}{}
		return nil
	}

	seenKeyIDs := make(map[string]struct{})
	if localKeyID != "" {
		seenKeyIDs[localKeyID] = struct{}{}
	}
	assertKeyIDNew := func(keyid string) error {
		if _, ok := seenKeyIDs[keyid]; ok {
			return fmt.Errorf("key ID %q is already used by another peer, a key ID can only appear once across all peers", keyid)
		}
		seenKeyIDs[keyid] = struct{}{}
		return nil
	}

	for _, peer := range multihost.GetAuthorizedClients() {
		if e := validatePeer(peer, false); e != nil {
			err = multierror.Append(err, fmt.Errorf("authorized client %q: %w", peer.GetInstanceId(), e))
		}
		if e := assertInstanceIDNew(peer.GetInstanceId()); e != nil {
			err = multierror.Append(err, fmt.Errorf("authorized client %q: %w", peer.GetInstanceId(), e))
		}
		if e := assertKeyIDNew(peer.GetKeyid()); e != nil {
			err = multierror.Append(err, fmt.Errorf("authorized client %q: %w", peer.GetInstanceId(), e))
		}
	}

	for _, peer := range multihost.GetKnownHosts() {
		if e := validatePeer(peer, true); e != nil {
			err = multierror.Append(err, fmt.Errorf("known host %q: %w", peer.GetInstanceId(), e))
		}
		if e := assertInstanceIDNew(peer.GetInstanceId()); e != nil {
			err = multierror.Append(err, fmt.Errorf("known host %q: %w", peer.GetInstanceId(), e))
		}
		if e := assertKeyIDNew(peer.GetKeyid()); e != nil {
			err = multierror.Append(err, fmt.Errorf("known host %q: %w", peer.GetInstanceId(), e))
		}
	}

	for i, token := range multihost.GetPairingTokens() {
		if _, e := permissions.NewPermissionSet(token.GetPermissions()); e != nil {
			err = multierror.Append(err, fmt.Errorf("pairing token %d (%q) permissions: %w", i, token.GetLabel(), e))
		}
	}

	return
}

func validatePeer(peer *v1.Multihost_Peer, isKnownHost bool) error {
	if e := validationutil.ValidateInstanceID(peer.InstanceId, validationutil.IDMaxLen); e != nil {
		return fmt.Errorf("id %q invalid: %w", peer.InstanceId, e)
	}

	if peer.GetKeyid() == "" {
		return errors.New("keyid must be specified")
	}

	if isKnownHost {
		if peer.InstanceUrl == "" {
			return errors.New("instance URL is required for known hosts")
		}
	}

	_, err := permissions.NewPermissionSet(peer.GetPermissions())
	if err != nil {
		return fmt.Errorf("peer permissions: %w", err)
	}

	return nil
}

// cleanupOrphanedRemoteReposAndPlans removes repos whose originInstanceId no
// longer matches any peer, then removes plans that reference those deleted repos.
func cleanupOrphanedRemoteReposAndPlans(c *v1.Config) {
	// Collect all peer instance IDs
	peerIDs := make(map[string]struct{})
	for _, peer := range c.GetMultihost().GetAuthorizedClients() {
		peerIDs[peer.GetInstanceId()] = struct{}{}
	}
	for _, peer := range c.GetMultihost().GetKnownHosts() {
		peerIDs[peer.GetInstanceId()] = struct{}{}
	}

	// Remove repos whose origin instance is no longer a peer
	removedRepos := make(map[string]struct{})
	c.Repos = slices.DeleteFunc(c.Repos, func(r *v1.Repo) bool {
		if r.OriginInstanceId == "" {
			return false
		}
		if _, ok := peerIDs[r.OriginInstanceId]; ok {
			return false
		}
		zap.S().Infof("removing orphaned remote repo %q (origin instance %q is no longer a peer)", r.Id, r.OriginInstanceId)
		removedRepos[r.Id] = struct{}{}
		return true
	})

	if len(removedRepos) == 0 {
		return
	}

	// Remove plans that reference deleted repos
	c.Plans = slices.DeleteFunc(c.Plans, func(p *v1.Plan) bool {
		if _, ok := removedRepos[p.Repo]; ok {
			zap.S().Infof("removing plan %q referencing orphaned remote repo %q", p.Id, p.Repo)
			return true
		}
		return false
	})
}
