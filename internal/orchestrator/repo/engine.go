package repo

import (
	"context"
	"io"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

// Engine identifies the backup CLI implementation backing a repository.
type Engine string

const (
	EngineRestic Engine = "restic"
	EngineRustic Engine = "rustic"
)

// EngineFromProto maps the protobuf Repo.Engine field to an Engine, defaulting
// unspecified (legacy) repos to EngineRestic.
func EngineFromProto(r *v1.Repo) Engine {
	if r != nil && r.GetEngine() == v1.Repo_ENGINE_RUSTIC {
		return EngineRustic
	}
	return EngineRestic
}

// ToProto maps an Engine value to its protobuf Repo.Engine enum representation.
func (e Engine) ToProto() v1.Repo_Engine {
	switch e {
	case EngineRustic:
		return v1.Repo_ENGINE_RUSTIC
	case EngineRestic:
		return v1.Repo_ENGINE_RESTIC
	default:
		return v1.Repo_ENGINE_UNSPECIFIED
	}
}

// CommandOpts holds engine-agnostic options resolved from variadic Option
// builders for RepoClient operations.
type CommandOpts struct {
	Tags                  []string
	GroupBy               *string
	Excludes              []string
	Iexcludes             []string
	ExcludeCaches         bool
	ParentSnapshot        string
	DryRun                bool
	MaxUnusedBytes        int64
	MaxUnusedPercent      float64
	ReadDataSubsetPercent float64
	SnapshotPath          string
	ExtraFlags            []string
	ExtraEnv              []string
	PrefixCmd             []string
}

// Option configures CommandOpts for a RepoClient invocation.
type Option func(*CommandOpts)

// ResolveOptions evaluates functional Options into a CommandOpts value.
func ResolveOptions(opts ...Option) CommandOpts {
	var resolved CommandOpts
	for _, opt := range opts {
		if opt != nil {
			opt(&resolved)
		}
	}
	return resolved
}

// WithTags attaches snapshot/filter tags to an operation.
func WithTags(tags ...string) Option {
	return func(o *CommandOpts) {
		o.Tags = append(o.Tags, tags...)
	}
}

// WithGroupBy overrides how snapshots are grouped during forget.
func WithGroupBy(groupBy string) Option {
	return func(o *CommandOpts) {
		v := groupBy
		o.GroupBy = &v
	}
}

// WithExcludes appends case-sensitive exclude patterns to a backup.
func WithExcludes(patterns ...string) Option {
	return func(o *CommandOpts) {
		o.Excludes = append(o.Excludes, patterns...)
	}
}

// WithIexcludes appends case-insensitive exclude patterns to a backup.
func WithIexcludes(patterns ...string) Option {
	return func(o *CommandOpts) {
		o.Iexcludes = append(o.Iexcludes, patterns...)
	}
}

// WithExcludeCaches instructs backups to skip cache directories containing CACHEDIR.TAG.
func WithExcludeCaches() Option {
	return func(o *CommandOpts) {
		o.ExcludeCaches = true
	}
}

// WithParentSnapshot sets the explicit parent snapshot ID for incremental backup scans.
func WithParentSnapshot(snapshotID string) Option {
	return func(o *CommandOpts) {
		o.ParentSnapshot = snapshotID
	}
}

// WithDryRun runs an operation in dry-run mode when supported.
func WithDryRun() Option {
	return func(o *CommandOpts) {
		o.DryRun = true
	}
}

// WithMaxUnusedBytes configures prune's absolute unused byte threshold.
func WithMaxUnusedBytes(bytes int64) Option {
	return func(o *CommandOpts) {
		o.MaxUnusedBytes = bytes
	}
}

// WithMaxUnusedPercent configures prune's unused percentage threshold.
func WithMaxUnusedPercent(percent float64) Option {
	return func(o *CommandOpts) {
		o.MaxUnusedPercent = percent
	}
}

// WithReadDataSubsetPercent configures check's read-data-subset percentage.
func WithReadDataSubsetPercent(percent float64) Option {
	return func(o *CommandOpts) {
		o.ReadDataSubsetPercent = percent
	}
}

// WithSnapshotPath selects a subpath inside a snapshot when restoring.
func WithSnapshotPath(snapshotPath string) Option {
	return func(o *CommandOpts) {
		o.SnapshotPath = snapshotPath
	}
}

// WithFlags passes raw engine-specific CLI flags through to the underlying command.
func WithFlags(flags ...string) Option {
	return func(o *CommandOpts) {
		o.ExtraFlags = append(o.ExtraFlags, flags...)
	}
}

// WithEnv passes extra KEY=VALUE environment entries through to the underlying command.
func WithEnv(env ...string) Option {
	return func(o *CommandOpts) {
		o.ExtraEnv = append(o.ExtraEnv, env...)
	}
}

// WithPrefixCommand prepends a wrapper executable and arguments (e.g. sandbox-exec)
// before the underlying engine binary for an individual command invocation.
func WithPrefixCommand(prefix ...string) Option {
	return func(o *CommandOpts) {
		o.PrefixCmd = append(o.PrefixCmd, prefix...)
	}
}

// RepoClient abstracts engine-specific CLI adapters (restic, rustic) behind a
// shared repository interface.
type RepoClient interface {
	Exists(ctx context.Context, opts ...Option) error
	Config(ctx context.Context, opts ...Option) (restic.RepoConfig, error)
	Init(ctx context.Context, opts ...Option) error
	Snapshots(ctx context.Context, opts ...Option) ([]*restic.Snapshot, error)
	Backup(ctx context.Context, paths []string, progressCallback func(*restic.BackupProgressEntry), opts ...Option) (*restic.BackupProgressEntry, error)
	ListDirectory(ctx context.Context, snapshotID, dirPath string, opts ...Option) ([]*restic.LsEntry, error)
	Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ...Option) (*restic.ForgetResult, error)
	ForgetSnapshot(ctx context.Context, snapshotID string, opts ...Option) error
	Prune(ctx context.Context, output io.Writer, opts ...Option) error
	Check(ctx context.Context, output io.Writer, opts ...Option) error
	Restore(ctx context.Context, snapshotID, target string, progressCallback func(*restic.RestoreProgressEntry), opts ...Option) (*restic.RestoreProgressEntry, error)
	Dump(ctx context.Context, snapshotID, filePath string, output io.Writer, opts ...Option) error
	Stats(ctx context.Context, opts ...Option) (*restic.RepoStats, error)
	AddTags(ctx context.Context, snapshotIDs, tags []string, opts ...Option) error
	Unlock(ctx context.Context, opts ...Option) error
	GenericCommand(ctx context.Context, args []string, opts ...Option) error
}
