package repo

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

type resticClient struct {
	repo *restic.Repo
}

var _ RepoClient = &resticClient{}

func newResticClient(repoConfig *v1.Repo, resticPath string) (*resticClient, error) {
	opts := []restic.GenericOption{restic.WithEnviron()}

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

	for _, e := range repoConfig.GetEnv() {
		opts = append(opts, restic.WithEnv(ExpandEnv(e)))
	}

	expandedURI := ExpandEnv(repoConfig.GetUri())

	flags, err := prepareResticFlags(expandedURI, repoConfig.Id, repoConfig.GetFlags())
	if err != nil {
		return nil, err
	}
	if len(flags) > 0 {
		opts = append(opts, restic.WithFlags(flags...))
	}

	extraOpts, err := resolveCommandPrefix(repoConfig.GetCommandPrefix())
	if err != nil {
		return nil, fmt.Errorf("resolve command prefix: %w", err)
	}
	opts = append(opts, extraOpts...)

	return &resticClient{
		repo: restic.NewRepo(resticPath, expandedURI, opts...),
	}, nil
}

func (c *resticClient) Exists(ctx context.Context) error {
	return c.repo.Exists(ctx)
}

func (c *resticClient) Config(ctx context.Context) (restic.RepoConfig, error) {
	return c.repo.Config(ctx)
}

func (c *resticClient) Init(ctx context.Context) error {
	return c.repo.Init(ctx)
}

func (c *resticClient) Snapshots(ctx context.Context, opts SnapshotsOpts) ([]*restic.Snapshot, error) {
	// Always pass --no-lock to avoid cancellation-orphaned listing locks and
	// allow snapshot browsing during repository maintenance.
	resticOpts := []restic.GenericOption{restic.WithFlags("--no-lock")}
	if len(opts.Tags) > 0 {
		resticOpts = append(resticOpts, restic.WithFlags("--tag", strings.Join(opts.Tags, ",")))
	}
	return c.repo.Snapshots(ctx, resticOpts...)
}

func (c *resticClient) Backup(ctx context.Context, opts BackupOpts, progressCallback func(*restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error) {
	var resticOpts []restic.GenericOption
	if opts.ExcludeCaches {
		resticOpts = append(resticOpts, restic.WithFlags("--exclude-caches"))
	}
	for _, tag := range opts.Tags {
		resticOpts = append(resticOpts, restic.WithFlags("--tag", tag))
	}
	for _, exclude := range opts.Excludes {
		resticOpts = append(resticOpts, restic.WithFlags("--exclude", exclude))
	}
	for _, iexclude := range opts.Iexcludes {
		resticOpts = append(resticOpts, restic.WithFlags("--iexclude", iexclude))
	}
	if opts.ParentSnapshot != "" {
		resticOpts = append(resticOpts, restic.WithFlags("--parent", opts.ParentSnapshot))
	}
	if len(opts.ExtraFlags) > 0 {
		resticOpts = append(resticOpts, restic.WithFlags(opts.ExtraFlags...))
	}
	if opts.DryRun {
		resticOpts = append(resticOpts, restic.WithFlags("--dry-run", "-vv"))
	}
	return c.repo.Backup(ctx, opts.Paths, progressCallback, resticOpts...)
}

func (c *resticClient) ListDirectory(ctx context.Context, snapshotID, dirPath string) ([]*restic.LsEntry, error) {
	_, entries, err := c.repo.ListDirectory(ctx, snapshotID, dirPath, restic.WithFlags("--no-lock"))
	return entries, err
}

func (c *resticClient) Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ForgetOpts) (*restic.ForgetResult, error) {
	var resticOpts []restic.GenericOption
	if len(opts.Tags) > 0 {
		resticOpts = append(resticOpts, restic.WithFlags("--tag", strings.Join(opts.Tags, ",")))
	}
	if opts.GroupBy != nil {
		resticOpts = append(resticOpts, restic.WithFlags("--group-by", *opts.GroupBy))
	}
	return c.repo.Forget(ctx, policy, resticOpts...)
}

func (c *resticClient) ForgetSnapshot(ctx context.Context, snapshotID string) error {
	return c.repo.ForgetSnapshot(ctx, snapshotID)
}

func (c *resticClient) Prune(ctx context.Context, output io.Writer, opts PruneOpts) error {
	var resticOpts []restic.GenericOption
	if opts.MaxUnusedBytes != 0 {
		resticOpts = append(resticOpts, restic.WithFlags("--max-unused", fmt.Sprintf("%vB", opts.MaxUnusedBytes)))
	} else {
		resticOpts = append(resticOpts, restic.WithFlags("--max-unused", fmt.Sprintf("%v%%", opts.MaxUnusedPercent)))
	}
	return c.repo.Prune(ctx, output, resticOpts...)
}

func (c *resticClient) Check(ctx context.Context, output io.Writer, opts CheckOpts) error {
	var resticOpts []restic.GenericOption
	if opts.ReadDataSubsetPercent > 0 {
		resticOpts = append(resticOpts, restic.WithFlags(fmt.Sprintf("--read-data-subset=%.4f%%", opts.ReadDataSubsetPercent)))
	}
	return c.repo.Check(ctx, output, resticOpts...)
}

func (c *resticClient) Restore(ctx context.Context, opts RestoreOpts, progressCallback func(*restic.RestoreProgressEntry)) (*restic.RestoreProgressEntry, error) {
	resticOpts := []restic.GenericOption{restic.WithFlags("--target", opts.Target)}
	snapshotSpec := opts.SnapshotID
	if opts.SnapshotPath != "" {
		normalizedPath := strings.ReplaceAll(opts.SnapshotPath, "\\", "/")
		dir := path.Dir(normalizedPath)
		base := path.Base(normalizedPath)
		if dir != "" {
			snapshotSpec = snapshotSpec + ":" + dir
		}
		if base != "" {
			resticOpts = append(resticOpts, restic.WithFlags("--include", "/"+escapeGlob(base)))
		}
	}
	return c.repo.Restore(ctx, snapshotSpec, progressCallback, resticOpts...)
}

func (c *resticClient) Dump(ctx context.Context, snapshotID, filePath string, output io.Writer) error {
	return c.repo.Dump(ctx, snapshotID, filePath, output)
}

func (c *resticClient) Stats(ctx context.Context) (*restic.RepoStats, error) {
	return c.repo.Stats(ctx)
}

func (c *resticClient) AddTags(ctx context.Context, snapshotIDs, tags []string) error {
	return c.repo.AddTags(ctx, snapshotIDs, tags)
}

func (c *resticClient) Unlock(ctx context.Context) error {
	return c.repo.Unlock(ctx)
}

func (c *resticClient) GenericCommand(ctx context.Context, args []string) error {
	return c.repo.GenericCommand(ctx, args)
}
