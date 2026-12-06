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

// SnapshotsOpts configures snapshot listing filters.
type SnapshotsOpts struct {
	Tags []string
}

// BackupOpts configures a backup invocation across backup engines.
type BackupOpts struct {
	Paths          []string
	Tags           []string
	Excludes       []string
	Iexcludes      []string
	ExcludeCaches  bool
	ParentSnapshot string
	ExtraFlags     []string
	DryRun         bool
}

// ForgetOpts configures forget filtering and grouping.
type ForgetOpts struct {
	Tags    []string
	GroupBy *string
}

// ForgetOption mutates ForgetOpts.
type ForgetOption func(*ForgetOpts)

// WithForgetTags filters forget candidates to snapshots carrying all specified tags.
func WithForgetTags(tags ...string) ForgetOption {
	return func(o *ForgetOpts) {
		o.Tags = append(o.Tags, tags...)
	}
}

// WithForgetGroupBy overrides how snapshots are grouped during forget.
func WithForgetGroupBy(groupBy string) ForgetOption {
	return func(o *ForgetOpts) {
		v := groupBy
		o.GroupBy = &v
	}
}

// PruneOpts configures prune retention thresholds.
type PruneOpts struct {
	MaxUnusedBytes   int64
	MaxUnusedPercent float64
}

// CheckOpts configures repository integrity checks.
type CheckOpts struct {
	ReadDataSubsetPercent float64
}

// RestoreOpts configures snapshot restore targets and paths.
type RestoreOpts struct {
	SnapshotID   string
	SnapshotPath string
	Target       string
}

// RepoClient abstracts engine-specific CLI adapters (restic, rustic) behind a
// shared repository interface.
type RepoClient interface {
	Exists(ctx context.Context) error
	Config(ctx context.Context) (restic.RepoConfig, error)
	Init(ctx context.Context) error
	Snapshots(ctx context.Context, opts SnapshotsOpts) ([]*restic.Snapshot, error)
	Backup(ctx context.Context, opts BackupOpts, progressCallback func(*restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error)
	ListDirectory(ctx context.Context, snapshotID, dirPath string) ([]*restic.LsEntry, error)
	Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ForgetOpts) (*restic.ForgetResult, error)
	ForgetSnapshot(ctx context.Context, snapshotID string) error
	Prune(ctx context.Context, output io.Writer, opts PruneOpts) error
	Check(ctx context.Context, output io.Writer, opts CheckOpts) error
	Restore(ctx context.Context, opts RestoreOpts, progressCallback func(*restic.RestoreProgressEntry)) (*restic.RestoreProgressEntry, error)
	Dump(ctx context.Context, snapshotID, filePath string, output io.Writer) error
	Stats(ctx context.Context) (*restic.RepoStats, error)
	AddTags(ctx context.Context, snapshotIDs, tags []string) error
	Unlock(ctx context.Context) error
	GenericCommand(ctx context.Context, args []string) error
}
