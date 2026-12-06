package repo

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/google/shlex"
	"go.uber.org/zap"
)

// RepoOrchestrator implements higher level repository operations on top of
// the restic package. It can be thought of as a controller for a repo.
type RepoOrchestrator struct {
	mu sync.Mutex

	config     *v1.Config
	repoConfig *v1.Repo
	repo       *restic.Repo
}

// ErrMissingRepoPassword is returned when a repository has no password source
// configured in its own config, flags, or the Backrest process environment.
var ErrMissingRepoPassword = errors.New("missing repo password: provide a password, set RESTIC_PASSWORD, RESTIC_PASSWORD_FILE, or RESTIC_PASSWORD_COMMAND in the repo or process environment, or pass --insecure-no-password")

var passwordEnvVars = []string{
	"RESTIC_PASSWORD",
	"RESTIC_PASSWORD_FILE",
	"RESTIC_PASSWORD_COMMAND",
}

// ValidateRepoPassword checks that repoConfig has a repository password source
// when executed by restic (an inline password, RESTIC_PASSWORD* in repo.Env or
// the process environment, or a password/--insecure-no-password flag).
func ValidateRepoPassword(repoConfig *v1.Repo) error {
	if repoConfig == nil {
		return errors.New("repo is required")
	}

	resolvedEnv := make(map[string]string, len(passwordEnvVars))
	for _, key := range passwordEnvVars {
		resolvedEnv[key] = os.Getenv(key)
	}

	if p := repoConfig.GetPassword(); p != "" {
		resolvedEnv["RESTIC_PASSWORD"] = p
		resolvedEnv["RESTIC_PASSWORD_FILE"] = ""
		resolvedEnv["RESTIC_PASSWORD_COMMAND"] = ""
	}

	for _, e := range repoConfig.GetEnv() {
		key, val, ok := strings.Cut(ExpandEnv(e), "=")
		if !ok {
			continue
		}
		if _, isPwVar := resolvedEnv[key]; isPwVar {
			resolvedEnv[key] = val
		}
	}

	for _, key := range passwordEnvVars {
		if resolvedEnv[key] != "" {
			return nil
		}
	}

	flagArgs, err := parseResticFlags(repoConfig.GetFlags(), repoConfig.GetId())
	if err != nil {
		return err
	}

	for i := 0; i < len(flagArgs); i++ {
		arg := flagArgs[i]
		switch {
		case arg == "--insecure-no-password":
			return nil
		case arg == "--password-file", arg == "-p", arg == "--password-command":
			if i+1 < len(flagArgs) && flagArgs[i+1] != "" {
				return nil
			}
		case strings.HasPrefix(arg, "--password-file=") && len(arg) > len("--password-file="):
			return nil
		case strings.HasPrefix(arg, "--password-command=") && len(arg) > len("--password-command="):
			return nil
		case strings.HasPrefix(arg, "-p=") && len(arg) > len("-p="):
			return nil
		case strings.HasPrefix(arg, "-p") && len(arg) > 2 && arg[2] != '=':
			return nil
		}
	}

	return ErrMissingRepoPassword
}

// NewRepoOrchestrator accepts a config and a repo that is configured with the properties of that config object.
func NewRepoOrchestrator(config *v1.Config, repoConfig *v1.Repo, resticPath string) (*RepoOrchestrator, error) {
	if config.Instance == "" {
		return nil, errors.New("instance is a required field in the backrest config")
	}

	var opts []restic.GenericOption
	opts = append(opts, restic.WithEnviron())

	if p := repoConfig.GetPassword(); p != "" {
		// Set config password last so it takes precedence over any RESTIC_PASSWORD
		// in the system environment (e.g. set via Docker Compose). Also clear
		// RESTIC_PASSWORD_FILE and RESTIC_PASSWORD_COMMAND so they cannot
		// override the password that the user configured in Backrest.
		opts = append(opts, restic.WithEnv(
			"RESTIC_PASSWORD="+p,
			"RESTIC_PASSWORD_FILE=",
			"RESTIC_PASSWORD_COMMAND=",
		))
	}

	if env := repoConfig.GetEnv(); len(env) != 0 {
		for _, e := range env {
			opts = append(opts, restic.WithEnv(ExpandEnv(e)))
		}
	}

	expandedURI := ExpandEnv(repoConfig.GetUri())

	flags, err := prepareResticFlags(expandedURI, repoConfig.Id, repoConfig.GetFlags())
	if err != nil {
		return nil, err
	}
	if len(flags) > 0 {
		opts = append(opts, restic.WithFlags(flags...))
	}

	// Resolve command prefix
	if extraOpts, err := resolveCommandPrefix(repoConfig.GetCommandPrefix()); err != nil {
		return nil, fmt.Errorf("resolve command prefix: %w", err)
	} else {
		opts = append(opts, extraOpts...)
	}

	repo := restic.NewRepo(resticPath, expandedURI, opts...)

	return &RepoOrchestrator{
		config:     config,
		repoConfig: repoConfig,
		repo:       repo,
	}, nil
}

func (r *RepoOrchestrator) logger(ctx context.Context) *zap.Logger {
	return logging.Logger(ctx, "[repo-manager] ").With(zap.String("repo", r.repoConfig.Id))
}

func (r *RepoOrchestrator) Exists(ctx context.Context) error {
	return r.repo.Exists(ctx)
}

func (r *RepoOrchestrator) Init(ctx context.Context) error {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	return r.repo.Init(ctx)
}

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

	snapshots, err := r.repo.Snapshots(ctx, restic.WithFlags("--tag", strings.Join(tags, ",")))
	if err != nil {
		return nil, fmt.Errorf("get snapshots for plan %q: %w", plan.Id, err)
	}
	sortSnapshotsByTime(snapshots)
	return snapshots, nil
}

func (r *RepoOrchestrator) Backup(ctx context.Context, plan *v1.Plan, dryRun bool, progressCallback func(event *restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error) {
	l := r.logger(ctx)
	l.Debug("repo orchestrator starting backup", zap.String("repo", r.repoConfig.Id))

	r.mu.Lock()
	defer r.mu.Unlock()

	snapshots, err := r.SnapshotsForPlan(ctx, plan)
	if err != nil {
		return nil, fmt.Errorf("failed to get snapshots for plan: %w", err)
	}

	l.Debug("got snapshots for plan", zap.String("repo", r.repoConfig.Id), zap.Int("count", len(snapshots)), zap.String("plan", plan.Id), zap.String("tag", TagForPlan(plan.Id)))

	startTime := time.Now()

	var opts []restic.GenericOption
	opts = append(opts, restic.WithFlags(
		"--exclude-caches",
		"--tag", TagForPlan(plan.Id),
	))

	if r.config.Instance != "" {
		opts = append(opts, restic.WithFlags("--tag", TagForInstance(r.config.Instance)))
	} else {
		zap.L().Warn("Creating a backup without an 'instance' tag as no value is set in the config. In a future backrest release this will be an error.")
	}

	for _, exclude := range plan.Excludes {
		opts = append(opts, restic.WithFlags("--exclude", exclude))
	}
	for _, iexclude := range plan.Iexcludes {
		opts = append(opts, restic.WithFlags("--iexclude", iexclude))
	}
	if len(snapshots) > 0 {
		opts = append(opts, restic.WithFlags("--parent", snapshots[len(snapshots)-1].Id))
	}

	for _, f := range plan.GetBackupFlags() {
		args, err := shlex.Split(f)
		if err != nil {
			return nil, fmt.Errorf("failed to parse backup flag %q for plan %q: %w", f, plan.Id, err)
		}
		opts = append(opts, restic.WithFlags(args...))
	}

	if dryRun {
		opts = append(opts, restic.WithFlags("--dry-run", "-vv"))
	}

	ctx, flush := forwardResticLogs(ctx)
	defer flush()
	l.Debug("starting backup", zap.String("plan", plan.Id))
	summary, err := r.repo.Backup(ctx, plan.Paths, progressCallback, opts...)
	if err != nil {
		return summary, fmt.Errorf("failed to backup: %w", err)
	}

	l.Debug("backup completed", zap.Duration("duration", time.Since(startTime)))
	return summary, nil
}

func (r *RepoOrchestrator) ListSnapshotFiles(ctx context.Context, snapshotId string, path string) ([]*v1.LsEntry, error) {
	ctx, flush := forwardResticLogs(ctx)
	defer flush()

	_, entries, err := r.repo.ListDirectory(ctx, snapshotId, path, restic.WithFlags("--no-lock"))
	if err != nil {
		return nil, fmt.Errorf("failed to list snapshot files: %w", err)
	}

	lsEnts := make([]*v1.LsEntry, 0, len(entries))
	for _, entry := range entries {
		lsEnts = append(lsEnts, entry.ToProto())
	}

	return lsEnts, nil
}

func (r *RepoOrchestrator) Forget(ctx context.Context, policy *v1.RetentionPolicy, opts ...restic.GenericOption) ([]*v1.ResticSnapshot, error) {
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

	result, err := r.repo.Forget(
		ctx, resticPolicy,
		opts...,
	)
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

	var opts []restic.GenericOption
	if policy.MaxUnusedBytes != 0 {
		opts = append(opts, restic.WithFlags("--max-unused", fmt.Sprintf("%vB", policy.MaxUnusedBytes)))
	} else {
		opts = append(opts, restic.WithFlags("--max-unused", fmt.Sprintf("%v%%", policy.MaxUnusedPercent)))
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

	var opts []restic.GenericOption
	if r.repoConfig.CheckPolicy != nil {
		switch m := r.repoConfig.CheckPolicy.Mode.(type) {
		case *v1.CheckPolicy_ReadDataSubsetPercent:
			if m.ReadDataSubsetPercent > 0 {
				opts = append(opts, restic.WithFlags(fmt.Sprintf("--read-data-subset=%.4f%%", m.ReadDataSubsetPercent)))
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

	r.logger(ctx).Debug("restore snapshot", zap.String("snapshot", snapshotId), zap.String("target", target))

	var opts []restic.GenericOption
	opts = append(opts, restic.WithFlags("--target", target))

	if snapshotPath != "" {
		normalizedPath := strings.ReplaceAll(snapshotPath, "\\", "/")

		dir := path.Dir(normalizedPath)
		base := path.Base(normalizedPath)

		if dir != "" {
			snapshotId = snapshotId + ":" + dir
		}
		if base != "" {
			opts = append(opts, restic.WithFlags("--include", "/"+escapeGlob(base)))
		}
	}

	summary, err := r.repo.Restore(ctx, snapshotId, func(event *restic.RestoreProgressEntry) {
		if progressCallback != nil {
			progressCallback(protoutil.RestoreProgressEntryToProto(event))
		}
	}, opts...)
	if err != nil {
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
	if !r.repoConfig.AutoUnlock {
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

// On Windows, restic's --include uses Go's path/filepath.Match, which treats
// '\' as a path separator (not an escape character) and rejects the POSIX
// class self-escape `[[]` / `[]]` as an invalid pattern. There is therefore
// no way to express a literal '[' or ']' as a match character on Windows.
//
// NTFS forbids '*' and '?' in real filenames, so the single-character
// wildcard '?' is safe to use as a stand-in for '[' and ']' in a leaf-name
// pattern: it can never collide with a sibling whose name is exactly the
// requested file. It may, however, match a same-length sibling whose name
// differs only in the position of the substituted bracket — typically zero,
// occasionally one or two real-world siblings.
//
// Trade-off: the prior behaviour silently restored zero files when the
// requested leaf had a bracket in its name (matches no snapshot path).
// With this fix the requested file is restored; same-length siblings may
// also land in the target dir. A caller that wants exact-set semantics
// should sweep the target after restore against the requested path list.
var windowsBracketReplacer = strings.NewReplacer(`[`, `?`, `]`, `?`)

func escapeGlob(s string) string {
	if runtime.GOOS == "windows" {
		return windowsBracketReplacer.Replace(s)
	}
	return globEscapeReplacer.Replace(s)
}

func parseResticFlags(rawFlags []string, repoID string) ([]string, error) {
	var parsedFlags []string
	for _, f := range rawFlags {
		args, err := shlex.Split(ExpandEnv(f))
		if err != nil {
			return nil, fmt.Errorf("parse flag %q for repo %q: %w", f, repoID, err)
		}
		parsedFlags = append(parsedFlags, args...)
	}
	return parsedFlags, nil
}

// SanitizeRepoFlags normalizes legacy sftp.args quoting and `-i @` syntax in
// repository flags while preserving shell quoting and unexpanded env vars.
func SanitizeRepoFlags(rawFlags []string) []string {
	if len(rawFlags) == 0 {
		return slices.Clone(rawFlags)
	}
	out := make([]string, len(rawFlags))
	for i, f := range rawFlags {
		out[i] = sanitizeSingleRepoFlag(f)
	}
	return out
}

func sanitizeSingleRepoFlag(f string) string {
	args, err := shlex.Split(f)
	if err != nil {
		return f
	}
	changed := mapResticOptionSegments(args, func(seg string) (string, bool) {
		val, ok := strings.CutPrefix(strings.TrimSpace(seg), "sftp.args=")
		if !ok {
			return seg, false
		}
		sanitized := sanitizeSftpArgsValue(val)
		if sanitized == val {
			return seg, false
		}
		return "sftp.args=" + sanitized, true
	}, true)
	if !changed {
		return f
	}
	return formatShellArgs(args)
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
		}, true)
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

func mapResticOptionSegments(args []string, fn func(seg string) (string, bool), csvQuote bool) bool {
	anyChanged := false
	forEachResticOption(args, func(opt string) string {
		segments := splitResticCSVOptions(opt)
		optChanged := false
		for i, seg := range segments {
			if updated, ok := fn(seg); ok {
				segments[i] = updated
				optChanged = true
			}
		}
		if !optChanged {
			return opt
		}
		anyChanged = true
		if csvQuote {
			for i, seg := range segments {
				segments[i] = quoteResticCSVField(seg)
			}
		}
		return strings.Join(segments, ",")
	})
	return anyChanged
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

func formatShellArgs(args []string) string {
	formatted := make([]string, len(args))
	for i, arg := range args {
		formatted[i] = formatShellArg(arg)
	}
	return strings.Join(formatted, " ")
}

func formatShellArg(arg string) string {
	if arg == "" {
		return "''"
	}
	if !strings.ContainsAny(arg, " \t\r\n'\"\\#") {
		return arg
	}
	for _, prefix := range []string{"--option=sftp.args=", "-osftp.args=", "sftp.args=", "--option="} {
		if val, ok := strings.CutPrefix(arg, prefix); ok && val != "" {
			return prefix + quoteShellValue(val)
		}
	}
	return quoteShellValue(arg)
}

func quoteShellValue(val string) string {
	if !strings.ContainsAny(val, " \t\r\n'\"\\#") {
		return val
	}
	if !strings.Contains(val, "'") && !strings.ContainsAny(val, "\r\n") {
		return "'" + val + "'"
	}
	var b strings.Builder
	b.Grow(len(val) + 4)
	b.WriteByte('"')
	for i := 0; i < len(val); i++ {
		switch val[i] {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(val[i])
		default:
			b.WriteByte(val[i])
		}
	}
	b.WriteByte('"')
	return b.String()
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
