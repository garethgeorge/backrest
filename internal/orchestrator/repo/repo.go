package repo

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/internal/security"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/google/shlex"
	"go.uber.org/zap"
)

// RepoOrchestrator implements higher level repository operations on top of
// an engine-specific RepoClient (restic or rustic). It can be thought of as a
// controller for a repo.
type RepoOrchestrator struct {
	mu sync.Mutex

	config         *v1.Config
	repoConfig     *v1.Repo
	engine         Engine
	repo           RepoClient
	securityPolicy *security.Policy
}

// ErrMissingRepoPassword is returned when a repository has no password source
// configured in its own config, flags, or the Backrest process environment.
var ErrMissingRepoPassword = errors.New("missing repo password: provide a password, set RESTIC_PASSWORD, RESTIC_PASSWORD_FILE, or RESTIC_PASSWORD_COMMAND in the repo or process environment, or pass --insecure-no-password")

// ErrMissingRusticRepoPassword is returned when a rustic repository has no
// password or masterkey source configured.
var ErrMissingRusticRepoPassword = errors.New("missing rustic repo credentials: provide a password, set RUSTIC_PASSWORD*, RUSTIC_KEY*, or RUSTIC_USE_PROFILE in the repo or process environment, or pass a rustic password/key/profile flag")

var passwordEnvVars = []string{
	"RESTIC_PASSWORD",
	"RESTIC_PASSWORD_FILE",
	"RESTIC_PASSWORD_COMMAND",
}

var rusticPasswordEnvVars = []string{
	"RUSTIC_PASSWORD",
	"RUSTIC_PASSWORD_FILE",
	"RUSTIC_PASSWORD_COMMAND",
	"RUSTIC_KEY",
	"RUSTIC_KEY_FILE",
	"RUSTIC_KEY_COMMAND",
	"RUSTIC_USE_PROFILE",
}

// ValidateRepoPassword checks that repoConfig has a repository password source
// for its configured engine (restic or rustic).
func ValidateRepoPassword(repoConfig *v1.Repo) error {
	if repoConfig == nil {
		return errors.New("repo is required")
	}

	expanded, err := config.ExpandSecrets(repoConfig)
	if err != nil {
		return fmt.Errorf("expand secrets for repo %q: %w", repoConfig.GetId(), err)
	}

	if EngineFromProto(expanded) == EngineRustic {
		return validateRusticRepoPassword(expanded)
	}
	return validateResticRepoPassword(expanded)
}

func resolveCredentialEnv(repoConfig *v1.Repo, envKeys []string, inlineKey string) map[string]string {
	resolvedEnv := make(map[string]string, len(envKeys))
	for _, key := range envKeys {
		resolvedEnv[key] = os.Getenv(key)
	}

	if p := repoConfig.GetPassword(); p != "" && inlineKey != "" {
		for _, k := range envKeys {
			resolvedEnv[k] = ""
		}
		resolvedEnv[inlineKey] = p
	}

	for _, e := range repoConfig.GetEnv() {
		key, val, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if _, isCredVar := resolvedEnv[key]; isCredVar {
			resolvedEnv[key] = val
		}
	}
	return resolvedEnv
}

func hasFlagWithValue(flagArgs []string, longNames []string, shortNames []string) bool {
	for i := 0; i < len(flagArgs); i++ {
		arg := flagArgs[i]
		for _, name := range longNames {
			if arg == name {
				if i+1 < len(flagArgs) && flagArgs[i+1] != "" {
					return true
				}
			} else if strings.HasPrefix(arg, name+"=") && len(arg) > len(name)+1 {
				return true
			}
		}
		for _, short := range shortNames {
			if arg == short {
				if i+1 < len(flagArgs) && flagArgs[i+1] != "" {
					return true
				}
			} else if strings.HasPrefix(arg, short+"=") && len(arg) > len(short)+1 {
				return true
			} else if strings.HasPrefix(arg, short) && len(arg) > len(short) && arg[len(short)] != '=' {
				return true
			}
		}
	}
	return false
}

func validateResticRepoPassword(repoConfig *v1.Repo) error {
	resolvedEnv := resolveCredentialEnv(repoConfig, passwordEnvVars, "RESTIC_PASSWORD")
	for _, key := range passwordEnvVars {
		if resolvedEnv[key] != "" {
			return nil
		}
	}

	flagArgs, err := parseRepoFlags(repoConfig.GetFlags(), repoConfig.GetId())
	if err != nil {
		return err
	}

	for _, arg := range flagArgs {
		if arg == "--insecure-no-password" {
			return nil
		}
	}
	if hasFlagWithValue(flagArgs, []string{"--password-file", "--password-command"}, []string{"-p"}) {
		return nil
	}

	return ErrMissingRepoPassword
}

func validateRusticRepoPassword(repoConfig *v1.Repo) error {
	flagArgs, err := parseRepoFlags(repoConfig.GetFlags(), repoConfig.GetId())
	if err != nil {
		return err
	}
	for _, arg := range flagArgs {
		if arg == "--insecure-no-password" {
			return errors.New("rustic does not support --insecure-no-password")
		}
	}

	resolvedEnv := resolveCredentialEnv(repoConfig, rusticPasswordEnvVars, "RUSTIC_PASSWORD")
	for _, key := range rusticPasswordEnvVars {
		if resolvedEnv[key] != "" {
			return nil
		}
	}

	if hasFlagWithValue(
		flagArgs,
		[]string{"--password", "--password-file", "--password-command", "--key", "--key-file", "--key-command", "--use-profile"},
		[]string{"-p", "-P"},
	) {
		return nil
	}

	return ErrMissingRusticRepoPassword
}

// NewRepoOrchestrator accepts a config and a repo that is configured with the properties of that config object.
func NewRepoOrchestrator(cfg *v1.Config, repoConfig *v1.Repo, resticPath string) (*RepoOrchestrator, error) {
	return NewRepoOrchestratorWithEngine(cfg, repoConfig, EngineFromProto(repoConfig), resticPath)
}

// NewRepoOrchestratorWithEngine instantiates a RepoOrchestrator backed by the given engine and binary path.
func NewRepoOrchestratorWithEngine(cfg *v1.Config, repoConfig *v1.Repo, engine Engine, binPath string) (*RepoOrchestrator, error) {
	return NewRepoOrchestratorWithPolicy(cfg, repoConfig, engine, binPath, nil)
}

// NewRepoOrchestratorWithPolicy instantiates a RepoOrchestrator with optional security policy enforcement and sandboxing.
func NewRepoOrchestratorWithPolicy(cfg *v1.Config, repoConfig *v1.Repo, engine Engine, binPath string, policy *security.Policy) (*RepoOrchestrator, error) {
	if cfg.Instance == "" {
		return nil, errors.New("instance is a required field in the backrest config")
	}

	if policy != nil {
		if err := policy.CheckRepo(repoConfig); err != nil {
			return nil, err
		}
	}

	expandedRepo, err := config.ExpandSecrets(repoConfig)
	if err != nil {
		return nil, fmt.Errorf("expand secrets for repo %q: %w", repoConfig.GetId(), err)
	}
	if policy != nil {
		if err := policy.CheckRepo(expandedRepo); err != nil {
			return nil, err
		}
	}

	var client RepoClient
	switch engine {
	case EngineRustic:
		client, err = newRusticClient(expandedRepo, binPath)
	case EngineRestic:
		client, err = newResticClient(expandedRepo, binPath)
	default:
		return nil, fmt.Errorf("unsupported repo engine %q", engine)
	}
	if err != nil {
		return nil, err
	}
	if policy != nil {
		client = newSandboxedRepoClient(client, policy, engine, expandedRepo)
	}

	return &RepoOrchestrator{
		config:         cfg,
		repoConfig:     repoConfig,
		engine:         engine,
		repo:           client,
		securityPolicy: policy,
	}, nil
}

// Engine returns the backup engine used by this repository orchestrator.
func (r *RepoOrchestrator) Engine() Engine {
	if r == nil {
		return EngineRestic
	}
	return r.engine
}

func (r *RepoOrchestrator) logger(ctx context.Context) *zap.Logger {
	return logging.Logger(ctx, "[repo-manager] ").With(zap.String("repo", r.repoConfig.Id))
}

func (r *RepoOrchestrator) Exists(ctx context.Context) error {
	return r.repo.Exists(ctx)
}

// ProbeSFTPStderr invokes OpenSSH directly with stdin attached to /dev/null and
// captures its stderr synchronously until ssh exits. This works around a race
// in restic's sftp backend where restic can exit on stdout EOF before draining
// ssh's stderr pipe. Returns ("", nil) if the repository is not a standard
// ssh-backed sftp repository (e.g. non-sftp URI or custom sftp.command).
func (r *RepoOrchestrator) ProbeSFTPStderr(ctx context.Context) (string, error) {
	if r.engine == EngineRustic {
		return "", nil
	}
	if r.securityPolicy != nil {
		if err := r.securityPolicy.RequireCapability(security.CapSubprocessBackends, "SFTP probe requires external SSH subprocess execution"); err != nil {
			return "", err
		}
	}
	expandedRepo, err := config.ExpandSecrets(r.repoConfig)
	if err != nil {
		return "", err
	}
	args, ok := sftpProbeArgs(expandedRepo.GetUri(), expandedRepo.GetId(), expandedRepo.GetFlags())
	if !ok {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, "ssh", args...)
	platformutil.SetPlatformOptions(cmd)
	cmd.Env = append(os.Environ(), expandedRepo.GetEnv()...)
	// cmd.Stdin left nil -> os.DevNull, so internal-sftp exits immediately on
	// EOF if authentication succeeds rather than hanging.
	cmd.Stdout = io.Discard
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	err = cmd.Run()
	return stderr.String(), err
}

func sftpProbeArgs(uri, repoID string, rawFlags []string) ([]string, bool) {
	if !strings.HasPrefix(uri, "sftp:") {
		return nil, false
	}

	flags, err := prepareResticFlags(uri, repoID, rawFlags)
	if err != nil {
		return nil, false
	}

	hasSftpCommand := false
	sftpArgs := ""
	forEachResticOption(flags, func(opt string) string {
		for _, seg := range splitResticCSVOptions(opt) {
			trimmed := strings.TrimSpace(seg)
			if strings.HasPrefix(trimmed, "sftp.command=") {
				hasSftpCommand = true
			}
			if val, ok := strings.CutPrefix(trimmed, "sftp.args="); ok {
				sftpArgs = val
			}
		}
		return opt
	})
	if hasSftpCommand {
		return nil, false
	}

	user, host, port, ok := parseSFTPUriTarget(uri)
	if !ok || host == "" || strings.HasPrefix(host, "-") || strings.HasPrefix(user, "-") || strings.HasPrefix(port, "-") {
		return nil, false
	}

	// Put -oBatchMode=yes first so OpenSSH first-match-wins keeps probing non-interactive.
	args := []string{"-oBatchMode=yes"}
	if port != "" {
		args = append(args, "-p", port)
	}
	if user != "" {
		args = append(args, "-l", user)
	}
	if sftpArgs != "" {
		extra, err := shlex.Split(sftpArgs)
		if err != nil {
			return nil, false
		}
		if len(extra) > 0 && extra[0] == "-oBatchMode=yes" {
			extra = extra[1:]
		}
		args = append(args, extra...)
	}
	args = append(args, "-s", "--", host, "sftp")
	return args, true
}

func parseSFTPUriTarget(uri string) (user, host, port string, ok bool) {
	switch {
	case strings.HasPrefix(uri, "sftp://"):
		u, err := url.Parse(uri)
		if err != nil {
			return "", "", "", false
		}
		if u.User != nil {
			user = u.User.Username()
		}
		host = u.Hostname()
		port = u.Port()
		if host == "" {
			return "", "", "", false
		}
		return user, host, port, true
	case strings.HasPrefix(uri, "sftp:"):
		rest := strings.TrimPrefix(uri, "sftp:")
		hostPart, _, hasColon := strings.Cut(rest, ":")
		if !hasColon || hostPart == "" {
			return "", "", "", false
		}
		if at := strings.LastIndex(hostPart, "@"); at != -1 {
			user = hostPart[:at]
			host = hostPart[at+1:]
		} else {
			host = hostPart
		}
		if host == "" {
			return "", "", "", false
		}
		return user, host, "", true
	default:
		return "", "", "", false
	}
}

func (r *RepoOrchestrator) Init(ctx context.Context) error {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	return r.repo.Init(ctx)
}

// Snapshots and SnapshotsForPlan use --no-lock unconditionally, matching
// ListSnapshotFiles below, to avoid cancellation-orphaned listing locks and
// allow snapshot browsing during repository maintenance.
// See https://github.com/garethgeorge/backrest/pull/892#discussion_r2330841541.
func (r *RepoOrchestrator) Snapshots(ctx context.Context) ([]*restic.Snapshot, error) {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	snapshots, err := r.repo.Snapshots(ctx)
	if err != nil {
		return nil, fmt.Errorf("get snapshots for repo %v: %w", r.repoConfig.Id, err)
	}
	sortSnapshotsByTime(snapshots)
	return snapshots, nil
}

func (r *RepoOrchestrator) SnapshotsForPlan(ctx context.Context, plan *v1.Plan) ([]*restic.Snapshot, error) {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	tags := []string{TagForPlan(plan.Id)}
	if r.config.Instance != "" {
		tags = append(tags, TagForInstance(r.config.Instance))
	}

	snapshots, err := r.repo.Snapshots(ctx, WithTags(tags...))
	if err != nil {
		return nil, fmt.Errorf("get snapshots for plan %q: %w", plan.Id, err)
	}
	sortSnapshotsByTime(snapshots)
	return snapshots, nil
}

func (r *RepoOrchestrator) Backup(ctx context.Context, plan *v1.Plan, paths []string, dryRun bool, progressCallback func(event *restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error) {
	l := r.logger(ctx)
	l.Debug("repo orchestrator starting backup", zap.String("repo", r.repoConfig.Id))

	if r.securityPolicy != nil {
		for _, p := range paths {
			if err := r.securityPolicy.CheckBackupPath(p); err != nil {
				return nil, err
			}
		}
		if err := r.securityPolicy.CheckBackupFlags(plan.GetBackupFlags()); err != nil {
			return nil, err
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	snapshots, err := r.SnapshotsForPlan(ctx, plan)
	if err != nil {
		return nil, fmt.Errorf("failed to get snapshots for plan: %w", err)
	}

	l.Debug("got snapshots for plan", zap.String("repo", r.repoConfig.Id), zap.Int("count", len(snapshots)), zap.String("plan", plan.Id), zap.String("tag", TagForPlan(plan.Id)))

	startTime := time.Now()

	opts := []Option{
		WithExcludeCaches(),
		WithTags(TagForPlan(plan.Id)),
	}
	if r.config.Instance != "" {
		opts = append(opts, WithTags(TagForInstance(r.config.Instance)))
	} else {
		zap.L().Warn("Creating a backup without an 'instance' tag as no value is set in the config. In a future backrest release this will be an error.")
	}

	if len(plan.Excludes) > 0 {
		opts = append(opts, WithExcludes(plan.Excludes...))
	}
	if len(plan.Iexcludes) > 0 {
		opts = append(opts, WithIexcludes(plan.Iexcludes...))
	}
	if len(snapshots) > 0 {
		opts = append(opts, WithParentSnapshot(snapshots[len(snapshots)-1].Id))
	}

	for _, f := range plan.GetBackupFlags() {
		args, err := shlex.Split(f)
		if err != nil {
			return nil, fmt.Errorf("failed to parse backup flag %q for plan %q: %w", f, plan.Id, err)
		}
		opts = append(opts, WithFlags(args...))
	}
	if dryRun {
		opts = append(opts, WithDryRun())
	}

	ctx, flush := forwardResticLogs(ctx)
	defer flush()
	l.Debug("starting backup", zap.String("plan", plan.Id))
	summary, err := r.repo.Backup(ctx, paths, progressCallback, opts...)
	if err != nil {
		return summary, fmt.Errorf("failed to backup: %w", err)
	}

	l.Debug("backup completed", zap.Duration("duration", time.Since(startTime)))
	return summary, nil
}

func (r *RepoOrchestrator) ListSnapshotFiles(ctx context.Context, snapshotId string, path string) ([]*v1.LsEntry, error) {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	entries, err := r.repo.ListDirectory(ctx, snapshotId, path)
	if err != nil {
		return nil, fmt.Errorf("failed to list snapshot files: %w", err)
	}

	lsEnts := make([]*v1.LsEntry, 0, len(entries))
	for _, entry := range entries {
		lsEnts = append(lsEnts, entry.ToProto())
	}

	return lsEnts, nil
}

func (r *RepoOrchestrator) Forget(ctx context.Context, policy *v1.RetentionPolicy, opts ...Option) ([]*v1.ResticSnapshot, error) {
	if policy == nil {
		return nil, fmt.Errorf("repo %q: forget called with nil retention policy", r.repoConfig.Id)
	}
	if protoutil.IsRetentionPolicyKeepAll(policy) {
		r.logger(ctx).Debug("skipping forget, retention policy is keep-all")
		return nil, nil
	}

	resticPolicy := protoutil.RetentionPolicyFromProto(policy)
	if resticPolicy == nil {
		return nil, fmt.Errorf("repo %q: forget called with invalid retention policy", r.repoConfig.Id)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	result, err := r.repo.Forget(ctx, resticPolicy, opts...)
	if err != nil {
		return nil, fmt.Errorf("forget for repo %v: %w", r.repoConfig.Id, err)
	}

	var forgotten []*v1.ResticSnapshot
	for _, snapshot := range result.Remove {
		snapshotProto := protoutil.SnapshotToProto(&snapshot)
		if err := protoutil.ValidateSnapshot(snapshotProto); err != nil {
			return nil, fmt.Errorf("snapshot validation failed: %w", err)
		}
		forgotten = append(forgotten, snapshotProto)
	}

	r.logger(ctx).Debug("forget snapshots", zap.Int("count", len(forgotten)), zap.Any("policy", policy))

	return forgotten, nil
}

func (r *RepoOrchestrator) ForgetSnapshot(ctx context.Context, snapshotId string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	r.logger(ctx).Debug("forget snapshot with ID", zap.String("snapshot", snapshotId), zap.String("repo", r.repoConfig.Id))
	return r.repo.ForgetSnapshot(ctx, snapshotId)
}

func (r *RepoOrchestrator) Prune(ctx context.Context, output io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	policy := r.repoConfig.PrunePolicy
	if policy == nil {
		policy = &v1.PrunePolicy{
			MaxUnusedPercent: 25,
		}
	}

	var opts []Option
	if policy.MaxUnusedBytes != 0 {
		opts = append(opts, WithMaxUnusedBytes(policy.MaxUnusedBytes))
	} else {
		opts = append(opts, WithMaxUnusedPercent(policy.MaxUnusedPercent))
	}

	r.logger(ctx).Debug("prune snapshots")
	err := r.repo.Prune(ctx, output, opts...)
	if err != nil {
		return fmt.Errorf("prune snapshots for repo %v: %w", r.repoConfig.Id, err)
	}
	return nil
}

func (r *RepoOrchestrator) Check(ctx context.Context, output io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	var opts []Option
	if r.repoConfig.CheckPolicy != nil {
		switch m := r.repoConfig.CheckPolicy.Mode.(type) {
		case *v1.CheckPolicy_ReadDataSubsetPercent:
			if m.ReadDataSubsetPercent > 0 {
				opts = append(opts, WithReadDataSubsetPercent(m.ReadDataSubsetPercent))
			}
		case *v1.CheckPolicy_StructureOnly:
		default:
		}
	}

	r.logger(ctx).Debug("checking repo")
	err := r.repo.Check(ctx, output, opts...)
	if err != nil {
		return fmt.Errorf("check repo %v: %w", r.repoConfig.Id, err)
	}
	return nil
}

func (r *RepoOrchestrator) Restore(ctx context.Context, snapshotId string, snapshotPath string, target string, progressCallback func(event *v1.RestoreProgressEntry)) (*v1.RestoreProgressEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	if runtime.GOOS == "windows" {
		target = platformutil.DenormalizeWindowsPath(target)
	}

	if r.securityPolicy != nil {
		if err := r.securityPolicy.CheckWritablePath(target); err != nil {
			return nil, err
		}
		if _, err := os.Lstat(target); err == nil {
			return nil, fmt.Errorf("target directory %q already exists", target)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return nil, fmt.Errorf("create restore parent directory for %q: %w", target, err)
		}
		if err := os.Mkdir(target, 0755); err != nil {
			if os.IsExist(err) {
				return nil, fmt.Errorf("target directory %q already exists", target)
			}
			return nil, fmt.Errorf("create restore target %q: %w", target, err)
		}
	}

	r.logger(ctx).Debug("restore snapshot", zap.String("snapshot", snapshotId), zap.String("target", target))

	var opts []Option
	if snapshotPath != "" {
		opts = append(opts, WithSnapshotPath(snapshotPath))
	}
	summary, err := r.repo.Restore(ctx, snapshotId, target, func(event *restic.RestoreProgressEntry) {
		if progressCallback != nil {
			progressCallback(protoutil.RestoreProgressEntryToProto(event))
		}
	}, opts...)
	if err != nil {
		if r.securityPolicy != nil {
			_ = os.Remove(target)
		}
		return nil, fmt.Errorf("restore snapshot %q for repo %v: %w", snapshotId, r.repoConfig.Id, err)
	}

	return protoutil.RestoreProgressEntryToProto(summary), nil
}

func (r *RepoOrchestrator) Dump(ctx context.Context, snapshotId string, snapshotPath string, output io.Writer) error {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()
	r.logger(ctx).Debug("dump snapshot", zap.String("snapshot", snapshotId), zap.String("path", snapshotPath))
	return r.repo.Dump(ctx, snapshotId, snapshotPath, output)
}

// UnlockIfAutoEnabled unlocks the repo if the auto unlock feature is enabled.
func (r *RepoOrchestrator) UnlockIfAutoEnabled(ctx context.Context) error {
	if r.engine == EngineRustic || !r.repoConfig.AutoUnlock {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	r.logger(ctx).Debug("auto-unlocking repo", zap.String("repo", r.repoConfig.Id))

	return r.repo.Unlock(ctx)
}

func (r *RepoOrchestrator) Unlock(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	r.logger(ctx).Debug("unlocking repo", zap.String("repo", r.repoConfig.Id))
	return r.repo.Unlock(ctx)
}

func (r *RepoOrchestrator) Stats(ctx context.Context) (*v1.RepoStats, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	r.logger(ctx).Debug("getting repo stats", zap.String("repo", r.repoConfig.Id))
	stats, err := r.repo.Stats(ctx)
	if err != nil {
		return nil, fmt.Errorf("stats for repo %v: %w", r.repoConfig.Id, err)
	}

	return protoutil.RepoStatsToProto(stats), nil
}

func (r *RepoOrchestrator) AddTags(ctx context.Context, snapshotIDs []string, tags []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	for idx, snapshotIDs := range chunkBy(snapshotIDs, 20) {
		r.logger(ctx).Debug("adding tag to snapshots", zap.Strings("snapshots", snapshotIDs), zap.Strings("tags", tags))
		if err := r.repo.AddTags(ctx, snapshotIDs, tags); err != nil {
			return fmt.Errorf("batch %v: %w", idx, err)
		}
	}

	return nil
}

// RunCommand runs a command in the repo's environment.
// NOTE: this function does not lock the repo.
func (r *RepoOrchestrator) RunCommand(ctx context.Context, command string, writer io.Writer) error {
	if r.securityPolicy != nil {
		if err := r.securityPolicy.RequireCapability(security.CapRunCommand, fmt.Sprintf("run command is disabled by security profile %q", r.securityPolicy.Profile())); err != nil {
			return err
		}
	}

	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	r.logger(ctx).Debug("running command", zap.String("command", command))
	args, err := shlex.Split(command)
	if err != nil {
		return fmt.Errorf("parse command: %w", err)
	}

	ctx = restic.ContextWithLogger(ctx, writer)
	return r.repo.GenericCommand(ctx, args)
}

func (r *RepoOrchestrator) Config() *v1.Repo {
	if r == nil {
		return nil
	}
	return r.repoConfig
}

func (r *RepoOrchestrator) RepoGUID() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg, err := r.repo.Config(context.Background())
	return cryptoutil.TruncateID(cfg.Id, cryptoutil.DefaultIDBits), err
}

func sortSnapshotsByTime(snapshots []*restic.Snapshot) {
	sort.SliceStable(snapshots, func(i, j int) bool {
		return snapshots[i].UnixTimeMs() < snapshots[j].UnixTimeMs()
	})
}

func chunkBy[T any](items []T, chunkSize int) (chunks [][]T) {
	for chunkSize < len(items) {
		items, chunks = items[chunkSize:], append(chunks, items[0:chunkSize:chunkSize])
	}
	return append(chunks, items)
}

var globEscapeReplacer = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

func escapeGlob(s string) string {
	if runtime.GOOS == "windows" {
		// filepath.Match disables backslash escaping on Windows, but the
		// character class "[[]" matches a literal '['. Outside a class, ']'
		// is already literal ("[]]" is invalid). Do not substitute '?': that
		// could restore and overwrite unselected siblings in the target.
		return strings.ReplaceAll(s, "[", "[[]")
	}
	return globEscapeReplacer.Replace(s)
}

func parseRepoFlags(rawFlags []string, repoID string) ([]string, error) {
	var parsedFlags []string
	for _, f := range rawFlags {
		args, err := shlex.Split(f)
		if err != nil {
			return nil, fmt.Errorf("parse flag %q for repo %q: %w", f, repoID, err)
		}
		parsedFlags = append(parsedFlags, args...)
	}
	return parsedFlags, nil
}

func parseResticFlags(rawFlags []string, repoID string) ([]string, error) {
	return parseRepoFlags(rawFlags, repoID)
}

func prepareResticFlags(uri, repoID string, rawFlags []string) ([]string, error) {
	parsedFlags, err := parseResticFlags(rawFlags, repoID)
	if err != nil {
		return nil, err
	}

	hasSftpCommand := false
	hasSftpArgs := false
	forEachResticOption(parsedFlags, func(opt string) string {
		if hasOptionKey(opt, "sftp.command") {
			hasSftpCommand = true
		}
		if hasOptionKey(opt, "sftp.args") {
			hasSftpArgs = true
		}
		return opt
	})

	if hasSftpArgs && !hasSftpCommand {
		mapResticOptionSegments(parsedFlags, func(seg string) (string, bool) {
			val, ok := strings.CutPrefix(strings.TrimSpace(seg), "sftp.args=")
			if !ok {
				return seg, false
			}
			val = sanitizeSftpArgsValue(val)
			if !strings.Contains(strings.ToLower(val), "batchmode") {
				if val == "" {
					val = "-oBatchMode=yes"
				} else {
					val = "-oBatchMode=yes " + val
				}
			}
			return "sftp.args=" + val, true
		})
	} else if !hasSftpArgs && !hasSftpCommand && strings.HasPrefix(uri, "sftp:") {
		parsedFlags = append(parsedFlags, "-o", "sftp.args=-oBatchMode=yes")
	}

	return parsedFlags, nil
}

func forEachResticOption(args []string, fn func(opt string) string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if rest, ok := strings.CutPrefix(arg, "--option="); ok {
			args[i] = "--option=" + fn(rest)
			continue
		}
		if rest, ok := strings.CutPrefix(arg, "-o"); ok && rest != "" {
			args[i] = "-o" + fn(rest)
			continue
		}
		if (arg == "-o" || arg == "--option") && i+1 < len(args) {
			args[i+1] = fn(args[i+1])
			i++
		}
	}
}

func mapResticOptionSegments(args []string, fn func(seg string) (string, bool)) {
	forEachResticOption(args, func(opt string) string {
		segments := splitResticCSVOptions(opt)
		changed := false
		for i, seg := range segments {
			if updated, ok := fn(seg); ok {
				segments[i] = updated
				changed = true
			}
		}
		if !changed {
			return opt
		}
		for i, seg := range segments {
			segments[i] = quoteResticCSVField(seg)
		}
		return strings.Join(segments, ",")
	})
}

func splitResticCSVOptions(opt string) []string {
	if opt == "" {
		return []string{""}
	}
	r := csv.NewReader(strings.NewReader(opt))
	r.FieldsPerRecord = -1
	if fields, err := r.Read(); err == nil {
		return fields
	}
	return splitCSVOptionsFallback(opt)
}

func splitCSVOptionsFallback(opt string) []string {
	var segments []string
	start := 0
	inSingle := false
	inDouble := false
	for i := 0; i < len(opt); i++ {
		c := opt[i]
		switch {
		case c == '\'' && !inDouble:
			if inSingle || strings.IndexByte(opt[i+1:], '\'') != -1 {
				inSingle = !inSingle
			}
		case c == '"' && !inSingle:
			if inDouble || strings.IndexByte(opt[i+1:], '"') != -1 {
				inDouble = !inDouble
			}
		case c == ',' && !inSingle && !inDouble:
			segments = append(segments, opt[start:i])
			start = i + 1
		}
	}
	segments = append(segments, opt[start:])
	return segments
}

func quoteResticCSVField(field string) string {
	if strings.ContainsAny(field, `",`) {
		return `"` + strings.ReplaceAll(field, `"`, `""`) + `"`
	}
	return field
}

func hasOptionKey(opt, key string) bool {
	prefix := key + "="
	for _, part := range splitResticCSVOptions(opt) {
		if strings.HasPrefix(strings.TrimSpace(part), prefix) {
			return true
		}
	}
	return false
}

// sanitizeSftpArgsValue rewrites legacy double-quoted paths inside sftp.args
// (which cause restic's CSV --option parser to fail with `bare " in non-quoted-field`)
// without altering backslashes (preserving Windows paths). Standalone paths
// with whitespace are wrapped in single quotes for restic's sftp splitter;
// OpenSSH -oKey="path with spaces" options preserve inner double quotes inside
// single quotes so OpenSSH does not split the option value on whitespace.
func sanitizeSftpArgsValue(val string) string {
	val = strings.ReplaceAll(val, "-i @", "-i ")
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' &&
		strings.HasPrefix(val[1:], "-") && !strings.Contains(val[1:len(val)-1], `"`) {
		val = val[1 : len(val)-1]
	}
	if !strings.Contains(val, `"`) {
		return val
	}

	var out []string
	var rawBuf strings.Builder
	var unquotedBuf strings.Builder
	hasDoubleQuote := false
	hasSingleQuote := false
	inSingle := false
	inDouble := false

	flush := func() {
		if rawBuf.Len() == 0 && !hasDoubleQuote {
			return
		}
		rawTok := rawBuf.String()
		unquotedTok := unquotedBuf.String()
		rawBuf.Reset()
		unquotedBuf.Reset()

		tok := unquotedTok
		if hasDoubleQuote && strings.ContainsAny(unquotedTok, " \t") && !hasSingleQuote {
			eqIdx := strings.IndexByte(unquotedTok, '=')
			dqIdx := strings.IndexByte(rawTok, '"')
			if eqIdx != -1 && dqIdx > eqIdx {
				// OpenSSH option like -oUserKnownHostsFile="/path with space/kh":
				// keep literal double quotes inside single quotes so ssh keeps the
				// spaced path as one file instead of splitting on whitespace.
				key := unquotedTok[:eqIdx]
				valPart := unquotedTok[eqIdx+1:]
				tok = "'" + key + `="` + valPart + `"` + "'"
			} else {
				tok = "'" + unquotedTok + "'"
			}
		} else if !hasDoubleQuote {
			tok = rawTok
		}
		hasDoubleQuote = false
		hasSingleQuote = false
		out = append(out, tok)
	}

	for i := 0; i < len(val); i++ {
		c := val[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
			hasSingleQuote = true
			rawBuf.WriteByte(c)
		case c == '"' && !inSingle:
			inDouble = !inDouble
			hasDoubleQuote = true
			rawBuf.WriteByte(c)
		case (c == ' ' || c == '\t') && !inSingle && !inDouble:
			flush()
		default:
			rawBuf.WriteByte(c)
			unquotedBuf.WriteByte(c)
		}
	}
	flush()
	return strings.Join(out, " ")
}
