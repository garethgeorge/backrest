package rustic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/djherbis/buffer"
	nio "github.com/djherbis/nio/v3"
	"github.com/garethgeorge/backrest/internal/ioutil"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/garethgeorge/backrest/pkg/restic"
)

var (
	emptyProfileMu   sync.Mutex
	emptyProfilePath string
)

func getEmptyProfilePath() (string, error) {
	emptyProfileMu.Lock()
	defer emptyProfileMu.Unlock()

	if emptyProfilePath != "" {
		if info, err := os.Stat(emptyProfilePath); err == nil && !info.IsDir() {
			return emptyProfilePath, nil
		}
		emptyProfilePath = ""
	}

	f, err := os.CreateTemp("", "backrest-rustic-empty-*.toml")
	if err != nil {
		return "", fmt.Errorf("create empty rustic profile: %w", err)
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("close empty rustic profile: %w", err)
	}
	emptyProfilePath = name
	return emptyProfilePath, nil
}

// Repo wraps the rustic CLI for a specific repository URI and configuration.
type Repo struct {
	cmd string
	uri string

	opts []GenericOption

	mu           sync.Mutex
	existsCached bool
	repoConfig   restic.RepoConfig
}

// NewRepo instantiates a new rustic repository handle.
func NewRepo(rusticBin string, uri string, opts ...GenericOption) *Repo {
	opts = append(slices.Clone(opts), WithEnv("RUSTIC_REPOSITORY="+uri))
	return &Repo{
		cmd:  rusticBin,
		uri:  uri,
		opts: opts,
	}
}

func hasProfileOverride(args []string, env []string) bool {
	for _, a := range args {
		if a == "-P" || a == "--use-profile" || strings.HasPrefix(a, "-P=") || strings.HasPrefix(a, "--use-profile=") || (strings.HasPrefix(a, "-P") && len(a) > 2) {
			return true
		}
	}
	for _, e := range env {
		if val, ok := strings.CutPrefix(e, "RUSTIC_USE_PROFILE="); ok && val != "" {
			return true
		}
	}
	return false
}

// commandWithContext builds an exec.Cmd placing global profile isolation before
// subcommand/args and separating positionalArgs after flags.
func (r *Repo) commandWithContext(ctx context.Context, subcommandArgs []string, positionalArgs []string, opts ...GenericOption) *exec.Cmd {
	opt := restic.ResolveGenericOpts(append(slices.Clone(r.opts), opts...)...)

	extraArgs := opt.ExtraArgs()
	extraEnv := opt.ExtraEnv()

	var cmdName string
	var cmdArgs []string
	prefixCmd := opt.PrefixCmd()
	if len(prefixCmd) > 0 {
		cmdName = prefixCmd[0]
		cmdArgs = append(cmdArgs, prefixCmd[1:]...)
		if r.cmd != "" {
			cmdArgs = append(cmdArgs, r.cmd)
		}
	} else {
		cmdName = r.cmd
	}

	// Suppress ambient rustic.toml loading unless the user explicitly specified a profile.
	if !hasProfileOverride(extraArgs, extraEnv) {
		if profPath, err := getEmptyProfilePath(); err == nil && profPath != "" {
			cmdArgs = append(cmdArgs, "--use-profile", profPath)
		}
	}

	cmdArgs = append(cmdArgs, subcommandArgs...)
	cmdArgs = append(cmdArgs, extraArgs...)
	cmdArgs = append(cmdArgs, positionalArgs...)

	cmd := exec.CommandContext(ctx, cmdName, cmdArgs...)
	platformutil.SetPlatformOptions(cmd)
	cmd.Env = append(cmd.Env, extraEnv...)
	return cmd
}

type outputOpts struct {
	stdErrWriters []io.Writer
	stdOutWriters []io.Writer
}

func withStdErrTo(writer io.Writer) func(cmd *exec.Cmd, opts *outputOpts) {
	return func(cmd *exec.Cmd, opts *outputOpts) {
		opts.stdErrWriters = append(opts.stdErrWriters, writer)
	}
}

func withStdOutTo(writer io.Writer) func(cmd *exec.Cmd, opts *outputOpts) {
	return func(cmd *exec.Cmd, opts *outputOpts) {
		opts.stdOutWriters = append(opts.stdOutWriters, writer)
	}
}

func withAllTo(writer io.Writer) func(cmd *exec.Cmd, opts *outputOpts) {
	if writer == nil {
		return func(cmd *exec.Cmd, opts *outputOpts) {}
	}
	return func(cmd *exec.Cmd, opts *outputOpts) {
		sw := &ioutil.SynchronizedWriter{W: writer}
		opts.stdErrWriters = append(opts.stdErrWriters, sw)
		opts.stdOutWriters = append(opts.stdOutWriters, sw)
	}
}

func (r *Repo) resolveOutput(opts ...GenericOption) io.Writer {
	return restic.ResolveGenericOpts(append(slices.Clone(r.opts), opts...)...).Output()
}

func withLogWriterFromContext(ctx context.Context) func(cmd *exec.Cmd, opts *outputOpts) {
	return func(cmd *exec.Cmd, opts *outputOpts) {
		logger := restic.LoggerFromContext(ctx)
		if logger != nil {
			sw := &ioutil.SynchronizedWriter{W: logger}
			_, _ = fmt.Fprintf(sw, "command: %q\n", cmd)
			opts.stdErrWriters = append(opts.stdErrWriters, sw)
			opts.stdOutWriters = append(opts.stdOutWriters, sw)
		}
	}
}

func (r *Repo) handleOutput(cmd *exec.Cmd, opts ...func(cmd *exec.Cmd, opts *outputOpts)) {
	o := &outputOpts{}
	for _, fn := range opts {
		fn(cmd, o)
	}

	if len(o.stdOutWriters) > 1 {
		cmd.Stdout = io.MultiWriter(o.stdOutWriters...)
	} else if len(o.stdOutWriters) == 1 {
		cmd.Stdout = o.stdOutWriters[0]
	}

	if len(o.stdErrWriters) > 1 {
		cmd.Stderr = io.MultiWriter(o.stdErrWriters...)
	} else if len(o.stdErrWriters) == 1 {
		cmd.Stderr = o.stdErrWriters[0]
	}
}

func (r *Repo) executeAndCaptureJSON(ctx context.Context, subcommandArgs []string, positionalArgs []string, opts ...GenericOption) ([]byte, *exec.Cmd, error) {
	errorCollector := restic.ErrorMessageCollector{}
	stdoutOutput := bytes.NewBuffer(nil)

	cmd := r.commandWithContext(ctx, subcommandArgs, positionalArgs, opts...)
	r.handleOutput(cmd, withStdErrTo(&errorCollector), withStdOutTo(stdoutOutput), withLogWriterFromContext(ctx))
	if err := cmd.Run(); err != nil {
		return nil, cmd, errorCollector.AddCmdOutputToError(cmd, err)
	}
	return stdoutOutput.Bytes(), cmd, nil
}

// Exists checks if the repository exists.
func (r *Repo) Exists(ctx context.Context, opts ...GenericOption) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.existsLocked(ctx, opts...)
}

func (r *Repo) existsLocked(ctx context.Context, opts ...GenericOption) error {
	if r.existsCached {
		return nil
	}

	output := bytes.NewBuffer(nil)
	errorCollector := restic.ErrorMessageCollector{}
	cmd := r.commandWithContext(ctx, []string{"cat", "config"}, nil, opts...)
	r.handleOutput(cmd, withAllTo(&errorCollector), withStdOutTo(output), withLogWriterFromContext(ctx))
	if err := cmd.Run(); err != nil {
		lowerOut := ""
		if errorCollector.Output != nil {
			lowerOut = strings.ToLower(errorCollector.Output.String())
		}
		if strings.Contains(lowerOut, "no repository config file found") {
			err = restic.ErrRepoNotFound
		}
		return errorCollector.AddCmdOutputToError(cmd, err)
	}

	var cfg restic.RepoConfig
	if _, _, err := restic.ParseJSONSkippingWarnings(output.Bytes(), &cfg); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, fmt.Errorf("command output is not valid JSON: %w", err))
	}

	r.repoConfig = cfg
	r.existsCached = true
	return nil
}

// Config returns the repository config (cached after Exists or Init).
func (r *Repo) Config(ctx context.Context, opts ...GenericOption) (restic.RepoConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.existsLocked(ctx, opts...); err != nil {
		return restic.RepoConfig{}, err
	}
	return r.repoConfig, nil
}

// Init initializes the repository if it does not already exist.
func (r *Repo) Init(ctx context.Context, opts ...GenericOption) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.existsLocked(ctx, opts...); err == nil {
		return nil
	}

	cmd := r.commandWithContext(ctx, []string{"init"}, nil, opts...)
	output := bytes.NewBuffer(nil)
	errorCollector := restic.ErrorMessageCollector{}
	r.handleOutput(cmd, withAllTo(&errorCollector), withStdOutTo(output), withAllTo(r.resolveOutput(opts...)), withLogWriterFromContext(ctx))

	if err := cmd.Run(); err != nil {
		combined := strings.ToLower(output.String())
		if errorCollector.Output != nil {
			combined += "\n" + strings.ToLower(errorCollector.Output.String())
		}
		if !strings.Contains(combined, "config file already exists") {
			return errorCollector.AddCmdOutputToError(cmd, err)
		}
	}

	// rustic init prints no JSON; verify and cache config via cat config.
	return r.existsLocked(ctx, opts...)
}

func (r *Repo) runDualPipeCommand(ctx context.Context, subcommandArgs []string, positionalArgs []string, scanStream func(io.Reader) error, opts ...GenericOption) (*exec.Cmd, error, error) {
	logger := restic.LoggerFromContext(ctx)
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmdCtx = restic.ContextWithLogger(cmdCtx, nil)

	cmd := r.commandWithContext(cmdCtx, subcommandArgs, positionalArgs, opts...)
	if logger != nil {
		_, _ = fmt.Fprintf(logger, "command: %q\n", cmd)
	}

	outReader, outWriter := nio.Pipe(buffer.New(8 * 1024))
	errReader, errWriter := nio.Pipe(buffer.New(8 * 1024))
	r.handleOutput(cmd, withStdOutTo(outWriter), withStdErrTo(errWriter))

	var wg sync.WaitGroup
	var outScanErr, errScanErr error
	startScanner := func(rd io.ReadCloser, dst *error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer rd.Close()
			if *dst = scanStream(rd); *dst != nil {
				cancel()
			}
		}()
	}
	startScanner(outReader, &outScanErr)
	startScanner(errReader, &errScanErr)

	cmdErr := cmd.Run()
	_ = outWriter.Close()
	_ = errWriter.Close()
	wg.Wait()
	return cmd, cmdErr, errors.Join(outScanErr, errScanErr)
}

// Backup runs `rustic backup --json-progress` on paths.
func (r *Repo) Backup(ctx context.Context, paths []string, progressCallback func(*restic.BackupProgressEntry), opts ...GenericOption) (*restic.BackupProgressEntry, error) {
	existing, skipped := restic.FilterExistingBackupPaths(paths, progressCallback)
	if len(paths) > 0 && len(existing) == 0 {
		return nil, fmt.Errorf("none of the backup paths exist: %s", strings.Join(skipped, ", "))
	}

	var positional []string
	if len(existing) > 0 {
		positional = append([]string{"--"}, existing...)
	}

	parser := newBackupProgressParser(restic.LoggerFromContext(ctx), progressCallback)
	cmd, cmdErr, scanErr := r.runDualPipeCommand(ctx, []string{"backup", "--json-progress", "--progress-interval", "500ms"}, positional, parser.scanStream, opts...)

	parser.mu.Lock()
	summary := parser.summary
	gotSummary := parser.gotSummary
	fatalErr := parser.fatalErr
	parser.mu.Unlock()

	if cmdErr != nil {
		if code, ok := exitCode(cmdErr); ok && code == 3 && scanErr == nil {
			return summary, newCmdError(cmd, fmt.Errorf("%w: %w", restic.ErrPartialBackup, parser.nonJSON.AddOutputToError(cmdErr)))
		}
		return summary, newCmdError(cmd, parser.nonJSON.AddOutputToError(fmt.Errorf("%w: %w", restic.ErrBackupFailed, errors.Join(cmdErr, fatalErr, scanErr))))
	}

	if scanErr != nil {
		return summary, newCmdError(cmd, parser.nonJSON.AddOutputToError(scanErr))
	}
	if fatalErr != nil {
		return summary, newCmdError(cmd, parser.nonJSON.AddOutputToError(fatalErr))
	}
	if !gotSummary || summary == nil {
		return summary, newCmdError(cmd, parser.nonJSON.AddOutputToError(errors.New("no summary event found")))
	}

	if len(skipped) > 0 {
		// The snapshot was created, but it does not cover every configured
		// path, so report it the same way as a partial backup.
		return summary, restic.ErrPartialBackup
	}
	return summary, nil
}

// Snapshots lists snapshots in the repository using `snapshots --json --group-by ""`.
func (r *Repo) Snapshots(ctx context.Context, opts ...GenericOption) ([]*restic.Snapshot, error) {
	stdoutBytes, cmd, err := r.executeAndCaptureJSON(ctx, []string{"snapshots", "--json", "--group-by", ""}, nil, opts...)
	if err != nil {
		return nil, err
	}

	var snapshots []*restic.Snapshot
	if _, _, err := restic.ParseJSONSkippingWarnings(stdoutBytes, &snapshots); err != nil {
		return nil, newCmdError(cmd, fmt.Errorf("command output is not valid JSON: %w", err))
	}
	for _, s := range snapshots {
		if s == nil {
			return nil, fmt.Errorf("invalid snapshot: unexpected null entry")
		}
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("invalid snapshot: %w", err)
		}
	}
	return snapshots, nil
}

// ListDirectory lists entries in snapshot:dirPath (non-recursively) via `ls --json --long`.
func (r *Repo) ListDirectory(ctx context.Context, snapshotId string, dirPath string, opts ...GenericOption) (*restic.Snapshot, []*restic.LsEntry, error) {
	normDir := normalizeSnapshotDir(dirPath)
	snapSpec := snapshotId + ":" + normDir

	stdoutBytes, cmd, err := r.executeAndCaptureJSON(ctx, []string{"ls", "--json", "--long"}, []string{snapSpec}, opts...)
	if err != nil {
		return nil, nil, err
	}

	entries, err := parseLsOutput(stdoutBytes, dirPath)
	if err != nil {
		return nil, nil, newCmdError(cmd, err)
	}
	return nil, entries, nil
}

// Forget applies retention policy and forgets matching snapshots.
func (r *Repo) Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ...GenericOption) (*restic.ForgetResult, error) {
	if policy == nil {
		return nil, errors.New("forget called with nil retention policy")
	}

	args := append([]string{"forget", "--json"}, retentionPolicyToFlags(policy)...)
	stdoutBytes, cmd, err := r.executeAndCaptureJSON(ctx, args, nil, opts...)
	if err != nil {
		return nil, err
	}

	result, err := parseForgetOutput(stdoutBytes)
	if err != nil {
		return nil, newCmdError(cmd, err)
	}
	return result, nil
}

// ForgetSnapshot removes a specific snapshot by ID.
func (r *Repo) ForgetSnapshot(ctx context.Context, snapshotId string, opts ...GenericOption) error {
	errorCollector := restic.ErrorMessageCollector{}
	cmd := r.commandWithContext(ctx, []string{"forget"}, []string{snapshotId}, opts...)
	r.handleOutput(cmd, withAllTo(&errorCollector), withLogWriterFromContext(ctx))
	if err := cmd.Run(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}
	return nil
}

// Prune removes unreferenced packs using rustic's default two-phase lock-free prune.
func (r *Repo) Prune(ctx context.Context, pruneOutput io.Writer, opts ...GenericOption) error {
	return r.runSimpleCommand(ctx, []string{"prune"}, pruneOutput, opts...)
}

// Check checks repository integrity.
func (r *Repo) Check(ctx context.Context, checkOutput io.Writer, opts ...GenericOption) error {
	return r.runSimpleCommand(ctx, []string{"check"}, checkOutput, opts...)
}

func (r *Repo) runSimpleCommand(ctx context.Context, args []string, outputWriter io.Writer, opts ...GenericOption) error {
	cmd := r.commandWithContext(ctx, args, nil, opts...)
	errorCollector := restic.ErrorMessageCollector{}
	// Capture combined stdout+stderr because rustic writes log::info! messages to stderr.
	if outputWriter != nil {
		r.handleOutput(cmd, withAllTo(outputWriter), withAllTo(&errorCollector), withLogWriterFromContext(ctx))
	} else {
		r.handleOutput(cmd, withAllTo(&errorCollector), withLogWriterFromContext(ctx))
	}
	if err := cmd.Run(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}
	return nil
}

// Restore restores snapshotSpec (e.g. "<id>" or "<id>:path/in/snap") into target.
func (r *Repo) Restore(ctx context.Context, snapshotSpec string, target string, callback func(*restic.RestoreProgressEntry), opts ...GenericOption) (*restic.RestoreProgressEntry, error) {
	parser := newRestoreProgressParser(restic.LoggerFromContext(ctx), callback)
	startTime := time.Now()
	cmd, cmdErr, scanErr := r.runDualPipeCommand(ctx, []string{"restore", "--json-progress", "--progress-interval", "500ms"}, []string{snapshotSpec, target}, parser.scanStream, opts...)
	elapsed := time.Since(startTime)

	parser.mu.Lock()
	fatalErr := parser.fatalErr
	parser.mu.Unlock()

	if cmdErr != nil || fatalErr != nil || scanErr != nil {
		combined := errors.Join(cmdErr, fatalErr, scanErr)
		return nil, newCmdError(cmd, parser.nonJSON.AddOutputToError(fmt.Errorf("%w: %w", restic.ErrRestoreFailed, combined)))
	}

	summary := parser.synthesizedSummary(elapsed)
	if callback != nil {
		callback(summary)
	}
	return summary, nil
}

// Dump streams file (raw) or directory (tar) from snapshotId:filePath to output.
func (r *Repo) Dump(ctx context.Context, snapshotId string, filePath string, output io.Writer, opts ...GenericOption) error {
	cleanPath := normalizeSnapshotDir(filePath)
	snapSpec := snapshotId + ":" + cleanPath

	cmd := r.commandWithContext(ctx, []string{"dump", "--archive", "auto"}, []string{snapSpec}, opts...)
	logWriter := restic.LoggerFromContext(ctx)
	if logWriter == nil {
		logWriter = io.Discard
	}
	errorCollector := restic.ErrorMessageCollector{}
	r.handleOutput(cmd, withStdOutTo(output), withStdErrTo(logWriter), withStdErrTo(&errorCollector))
	if err := cmd.Run(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}
	return nil
}

// Stats computes repository statistics from `rustic repoinfo --json`.
func (r *Repo) Stats(ctx context.Context, opts ...GenericOption) (*restic.RepoStats, error) {
	stdoutBytes, cmd, err := r.executeAndCaptureJSON(ctx, []string{"repoinfo", "--json"}, nil, opts...)
	if err != nil {
		return nil, err
	}
	stats, err := parseRepoInfoOutput(stdoutBytes)
	if err != nil {
		return nil, newCmdError(cmd, err)
	}
	return stats, nil
}

// AddTags adds tags to the specified snapshots.
func (r *Repo) AddTags(ctx context.Context, snapshotIDs []string, tags []string, opts ...GenericOption) error {
	args := []string{"tag", "--add", strings.Join(tags, ",")}
	errorCollector := restic.ErrorMessageCollector{}
	cmd := r.commandWithContext(ctx, args, snapshotIDs, opts...)
	r.handleOutput(cmd, withAllTo(&errorCollector), withLogWriterFromContext(ctx))
	if err := cmd.Run(); err != nil {
		return errorCollector.AddCmdOutputToError(cmd, err)
	}
	return nil
}

// Unlock is a no-op because rustic uses lock-free append-only repository semantics.
func (r *Repo) Unlock(ctx context.Context, opts ...GenericOption) error {
	if out := r.resolveOutput(opts...); out != nil {
		_, _ = io.WriteString(out, "rustic repositories are lock-free; no unlock required\n")
	}
	return nil
}

// GenericCommand executes an arbitrary rustic command against the repository.
func (r *Repo) GenericCommand(ctx context.Context, args []string, opts ...GenericOption) error {
	cmd := r.commandWithContext(ctx, args, nil, opts...)
	r.handleOutput(cmd, withLogWriterFromContext(ctx))
	if err := cmd.Run(); err != nil {
		return err
	}
	return nil
}

func retentionPolicyToFlags(r *restic.RetentionPolicy) []string {
	if r == nil {
		return nil
	}
	var flags []string
	if r.KeepLastN != 0 {
		flags = append(flags, "--keep-last", fmt.Sprintf("%d", r.KeepLastN))
	}
	if r.KeepHourly != 0 {
		flags = append(flags, "--keep-hourly", fmt.Sprintf("%d", r.KeepHourly))
	}
	if r.KeepDaily != 0 {
		flags = append(flags, "--keep-daily", fmt.Sprintf("%d", r.KeepDaily))
	}
	if r.KeepWeekly != 0 {
		flags = append(flags, "--keep-weekly", fmt.Sprintf("%d", r.KeepWeekly))
	}
	if r.KeepMonthly != 0 {
		flags = append(flags, "--keep-monthly", fmt.Sprintf("%d", r.KeepMonthly))
	}
	if r.KeepYearly != 0 {
		flags = append(flags, "--keep-yearly", fmt.Sprintf("%d", r.KeepYearly))
	}
	if r.KeepWithinDuration != "" {
		flags = append(flags, "--keep-within", r.KeepWithinDuration)
	}
	return flags
}

// GenericOpts holds command customization options, shared with pkg/restic.
type GenericOpts = restic.GenericOpts

// GenericOption mutates GenericOpts for a Repo or individual command call.
type GenericOption = restic.GenericOption

var (
	WithFlags             = restic.WithFlags
	WithEnv               = restic.WithEnv
	WithEnviron           = restic.WithEnviron
	WithPropagatedEnvVars = restic.WithPropagatedEnvVars
	WithPrefixCommand     = restic.WithPrefixCommand
	WithOutput            = restic.WithOutput
)
