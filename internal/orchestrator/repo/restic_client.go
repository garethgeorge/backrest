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
		opts = append(opts, restic.WithEnv(e))
	}

	uri := repoConfig.GetUri()

	flags, err := prepareResticFlags(uri, repoConfig.Id, repoConfig.GetFlags())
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
		repo: restic.NewRepo(resticPath, uri, opts...),
	}, nil
}

func passthroughGenericOpts(o CommandOpts) []restic.GenericOption {
	var opts []restic.GenericOption
	if len(o.ExtraFlags) > 0 {
		opts = append(opts, restic.WithFlags(o.ExtraFlags...))
	}
	if len(o.ExtraEnv) > 0 {
		opts = append(opts, restic.WithEnv(o.ExtraEnv...))
	}
	return opts
}

func genericOptsWithOutput(output io.Writer, opts ...Option) []restic.GenericOption {
	genericOpts := passthroughGenericOpts(ResolveOptions(opts...))
	if output != nil {
		genericOpts = append(genericOpts, restic.WithOutput(output))
	}
	return genericOpts
}

func (c *resticClient) Exists(ctx context.Context, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.Exists(ctx, passthroughGenericOpts(o)...)
}

func (c *resticClient) Config(ctx context.Context, opts ...Option) (restic.RepoConfig, error) {
	o := ResolveOptions(opts...)
	return c.repo.Config(ctx, passthroughGenericOpts(o)...)
}

func (c *resticClient) Init(ctx context.Context, output io.Writer, opts ...Option) error {
	return c.repo.Init(ctx, genericOptsWithOutput(output, opts...)...)
}

func (c *resticClient) Snapshots(ctx context.Context, opts ...Option) ([]*restic.Snapshot, error) {
	o := ResolveOptions(opts...)
	// Always pass --no-lock to avoid cancellation-orphaned listing locks and
	// allow snapshot browsing during repository maintenance.
	resticOpts := []restic.GenericOption{restic.WithFlags("--no-lock")}
	if len(o.Tags) > 0 {
		resticOpts = append(resticOpts, restic.WithFlags("--tag", strings.Join(o.Tags, ",")))
	}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Snapshots(ctx, resticOpts...)
}

func (c *resticClient) Backup(ctx context.Context, paths []string, progressCallback func(*restic.BackupProgressEntry), opts ...Option) (*restic.BackupProgressEntry, error) {
	o := ResolveOptions(opts...)
	var resticOpts []restic.GenericOption
	if o.ExcludeCaches {
		resticOpts = append(resticOpts, restic.WithFlags("--exclude-caches"))
	}
	if len(o.Tags) > 0 {
		resticOpts = append(resticOpts, restic.WithTags(o.Tags...))
	}
	for _, exclude := range o.Excludes {
		resticOpts = append(resticOpts, restic.WithFlags("--exclude", exclude))
	}
	for _, iexclude := range o.Iexcludes {
		resticOpts = append(resticOpts, restic.WithFlags("--iexclude", iexclude))
	}
	if o.ParentSnapshot != "" {
		resticOpts = append(resticOpts, restic.WithFlags("--parent", o.ParentSnapshot))
	}
	if o.DryRun {
		resticOpts = append(resticOpts, restic.WithFlags("--dry-run", "-vv"))
	}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Backup(ctx, paths, progressCallback, resticOpts...)
}

func (c *resticClient) ListDirectory(ctx context.Context, snapshotID, dirPath string, opts ...Option) ([]*restic.LsEntry, error) {
	o := ResolveOptions(opts...)
	resticOpts := []restic.GenericOption{restic.WithFlags("--no-lock")}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	_, entries, err := c.repo.ListDirectory(ctx, snapshotID, dirPath, resticOpts...)
	return entries, err
}

// ListRecursive implements recursiveLister.
func (c *resticClient) ListRecursive(ctx context.Context, snapshotID string, maxEntries int, opts ...Option) ([]*restic.LsEntry, error) {
	o := ResolveOptions(opts...)
	resticOpts := []restic.GenericOption{restic.WithFlags("--no-lock")}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.ListRecursive(ctx, snapshotID, "", maxEntries, resticOpts...)
}

func (c *resticClient) Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ...Option) (*restic.ForgetResult, error) {
	o := ResolveOptions(opts...)
	var resticOpts []restic.GenericOption
	if len(o.Tags) > 0 {
		resticOpts = append(resticOpts, restic.WithFlags("--tag", strings.Join(o.Tags, ",")))
	}
	if o.GroupBy != nil {
		resticOpts = append(resticOpts, restic.WithFlags("--group-by", *o.GroupBy))
	}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Forget(ctx, policy, resticOpts...)
}

func (c *resticClient) ForgetSnapshot(ctx context.Context, snapshotID string, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.ForgetSnapshot(ctx, snapshotID, passthroughGenericOpts(o)...)
}

func (c *resticClient) Prune(ctx context.Context, output io.Writer, opts ...Option) error {
	o := ResolveOptions(opts...)
	var resticOpts []restic.GenericOption
	if o.MaxUnusedBytes != 0 {
		resticOpts = append(resticOpts, restic.WithFlags("--max-unused", fmt.Sprintf("%vB", o.MaxUnusedBytes)))
	} else {
		resticOpts = append(resticOpts, restic.WithFlags("--max-unused", fmt.Sprintf("%v%%", o.MaxUnusedPercent)))
	}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Prune(ctx, output, resticOpts...)
}

func (c *resticClient) Check(ctx context.Context, output io.Writer, opts ...Option) error {
	o := ResolveOptions(opts...)
	var resticOpts []restic.GenericOption
	if o.ReadDataSubsetPercent > 0 {
		resticOpts = append(resticOpts, restic.WithFlags(fmt.Sprintf("--read-data-subset=%.4f%%", o.ReadDataSubsetPercent)))
	}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Check(ctx, output, resticOpts...)
}

func resticRestoreSpec(snapshotID, snapshotPath string) (string, string) {
	normalized := strings.TrimRight(strings.ReplaceAll(snapshotPath, "\\", "/"), "/")
	if normalized == "" {
		return snapshotID, ""
	}
	spec := snapshotID
	if dir := path.Dir(normalized); dir != "" {
		spec += ":" + dir
	}
	if base := path.Base(normalized); base != "" {
		return spec, "/" + escapeGlob(base)
	}
	return spec, ""
}

func (c *resticClient) Restore(ctx context.Context, snapshotID, target string, progressCallback func(*restic.RestoreProgressEntry), opts ...Option) (*restic.RestoreProgressEntry, error) {
	o := ResolveOptions(opts...)
	resticOpts := []restic.GenericOption{restic.WithFlags("--target", target)}
	snapshotSpec, include := resticRestoreSpec(snapshotID, o.SnapshotPath)
	if include != "" {
		resticOpts = append(resticOpts, restic.WithFlags("--include", include))
	}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Restore(ctx, snapshotSpec, progressCallback, resticOpts...)
}

func (c *resticClient) Dump(ctx context.Context, snapshotID, filePath string, output io.Writer, opts ...Option) error {
	o := ResolveOptions(opts...)
	// Always pass --no-lock so cancelled downloads cannot leave orphaned
	// repository locks and downloads work during repository maintenance.
	resticOpts := []restic.GenericOption{restic.WithFlags("--no-lock")}
	resticOpts = append(resticOpts, passthroughGenericOpts(o)...)
	return c.repo.Dump(ctx, snapshotID, filePath, output, resticOpts...)
}

func (c *resticClient) Stats(ctx context.Context, opts ...Option) (*restic.RepoStats, error) {
	o := ResolveOptions(opts...)
	return c.repo.Stats(ctx, passthroughGenericOpts(o)...)
}

func (c *resticClient) AddTags(ctx context.Context, snapshotIDs, tags []string, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.AddTags(ctx, snapshotIDs, tags, passthroughGenericOpts(o)...)
}

func (c *resticClient) Unlock(ctx context.Context, output io.Writer, opts ...Option) error {
	return c.repo.Unlock(ctx, genericOptsWithOutput(output, opts...)...)
}

func (c *resticClient) GenericCommand(ctx context.Context, args []string, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.GenericCommand(ctx, args, passthroughGenericOpts(o)...)
}
