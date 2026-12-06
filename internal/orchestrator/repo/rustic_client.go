package repo

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/pkg/rustic"
)

type rusticClient struct {
	repo *rustic.Repo
}

var _ RepoClient = &rusticClient{}

func newRusticClient(repoConfig *v1.Repo, rusticPath string) (*rusticClient, error) {
	var opts []rustic.GenericOption
	if p := repoConfig.GetPassword(); p != "" {
		// Filter out ambient RUSTIC_PASSWORD* overrides rather than setting empty
		// strings: rustic's clap parser treats `RUSTIC_PASSWORD_FILE=""` as an
		// invalid empty flag value.
		opts = append(opts,
			rustic.WithEnv(filteredEnviron("RUSTIC_PASSWORD", "RUSTIC_PASSWORD_FILE", "RUSTIC_PASSWORD_COMMAND")...),
			rustic.WithEnv("RUSTIC_PASSWORD="+p),
		)
	} else {
		opts = append(opts, rustic.WithEnviron())
	}

	for _, e := range repoConfig.GetEnv() {
		opts = append(opts, rustic.WithEnv(ExpandEnv(e)))
	}

	expandedURI := ExpandEnv(repoConfig.GetUri())

	flags, err := parseRepoFlags(repoConfig.GetFlags(), repoConfig.GetId())
	if err != nil {
		return nil, err
	}
	if len(flags) > 0 {
		opts = append(opts, rustic.WithFlags(flags...))
	}

	prefixCmds, err := resolveCommandPrefixArgs(repoConfig.GetCommandPrefix())
	if err != nil {
		return nil, fmt.Errorf("resolve command prefix: %w", err)
	}
	for _, cmd := range prefixCmds {
		opts = append(opts, rustic.WithPrefixCommand(cmd...))
	}

	return &rusticClient{
		repo: rustic.NewRepo(rusticPath, expandedURI, opts...),
	}, nil
}

func filteredEnviron(excludeKeys ...string) []string {
	excluded := make(map[string]struct{}, len(excludeKeys))
	for _, k := range excludeKeys {
		excluded[k] = struct{}{}
	}
	environ := os.Environ()
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		k, _, _ := strings.Cut(entry, "=")
		if _, skip := excluded[k]; skip {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (c *rusticClient) Exists(ctx context.Context) error {
	return c.repo.Exists(ctx)
}

func (c *rusticClient) Config(ctx context.Context) (restic.RepoConfig, error) {
	return c.repo.Config(ctx)
}

func (c *rusticClient) Init(ctx context.Context) error {
	return c.repo.Init(ctx)
}

func (c *rusticClient) Snapshots(ctx context.Context, opts SnapshotsOpts) ([]*restic.Snapshot, error) {
	var rusticOpts []rustic.GenericOption
	if len(opts.Tags) > 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--filter-tags", strings.Join(opts.Tags, ",")))
	}
	return c.repo.Snapshots(ctx, rusticOpts...)
}

func (c *rusticClient) Backup(ctx context.Context, opts BackupOpts, progressCallback func(*restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error) {
	var rusticOpts []rustic.GenericOption
	if opts.ExcludeCaches {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--exclude-if-present", "CACHEDIR.TAG"))
	}
	for _, tag := range opts.Tags {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--tag", tag))
	}
	for _, exc := range opts.Excludes {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--glob", negateGlobPattern(exc)))
	}
	for _, iexc := range opts.Iexcludes {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--iglob", negateGlobPattern(iexc)))
	}
	if opts.ParentSnapshot != "" {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--parent", opts.ParentSnapshot))
	}
	if len(opts.ExtraFlags) > 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags(opts.ExtraFlags...))
	}
	if opts.DryRun {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--dry-run", "--log-level", "debug"))
	}
	return c.repo.Backup(ctx, opts.Paths, progressCallback, rusticOpts...)
}

func negateGlobPattern(pattern string) string {
	if strings.HasPrefix(pattern, "!") {
		return pattern[1:]
	}
	return "!" + pattern
}

func (c *rusticClient) ListDirectory(ctx context.Context, snapshotID, dirPath string) ([]*restic.LsEntry, error) {
	_, entries, err := c.repo.ListDirectory(ctx, snapshotID, dirPath)
	return entries, err
}

func (c *rusticClient) Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ForgetOpts) (*restic.ForgetResult, error) {
	var rusticOpts []rustic.GenericOption
	if len(opts.Tags) > 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--filter-tags", strings.Join(opts.Tags, ",")))
	}
	if opts.GroupBy != nil {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--group-by", *opts.GroupBy))
	}
	return c.repo.Forget(ctx, policy, rusticOpts...)
}

func (c *rusticClient) ForgetSnapshot(ctx context.Context, snapshotID string) error {
	return c.repo.ForgetSnapshot(ctx, snapshotID)
}

func (c *rusticClient) Prune(ctx context.Context, output io.Writer, opts PruneOpts) error {
	var rusticOpts []rustic.GenericOption
	if opts.MaxUnusedBytes != 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--max-unused", fmt.Sprintf("%dB", opts.MaxUnusedBytes)))
	} else {
		// rustic's LimitOption::Percentage only accepts integer percentages.
		pct := int64(math.Round(opts.MaxUnusedPercent))
		if pct < 0 {
			pct = 0
		}
		rusticOpts = append(rusticOpts, rustic.WithFlags("--max-unused", fmt.Sprintf("%d%%", pct)))
	}
	return c.repo.Prune(ctx, output, rusticOpts...)
}

func (c *rusticClient) Check(ctx context.Context, output io.Writer, opts CheckOpts) error {
	var rusticOpts []rustic.GenericOption
	if opts.ReadDataSubsetPercent > 0 {
		// rustic's clap definition requires --read-data alongside --read-data-subset.
		rusticOpts = append(rusticOpts, rustic.WithFlags("--read-data", fmt.Sprintf("--read-data-subset=%.4f%%", opts.ReadDataSubsetPercent)))
	}
	return c.repo.Check(ctx, output, rusticOpts...)
}

func (c *rusticClient) Restore(ctx context.Context, opts RestoreOpts, progressCallback func(*restic.RestoreProgressEntry)) (*restic.RestoreProgressEntry, error) {
	normPath := strings.Trim(strings.ReplaceAll(opts.SnapshotPath, "\\", "/"), "/")
	snapSpec := opts.SnapshotID
	dest := opts.Target
	if normPath != "" {
		if err := os.MkdirAll(opts.Target, 0755); err != nil {
			return nil, fmt.Errorf("create restore target directory %q: %w", opts.Target, err)
		}
		snapSpec = opts.SnapshotID + ":" + normPath
		dest = filepath.Join(opts.Target, path.Base(normPath))
	}
	return c.repo.Restore(ctx, snapSpec, dest, progressCallback)
}

func (c *rusticClient) Dump(ctx context.Context, snapshotID, filePath string, output io.Writer) error {
	return c.repo.Dump(ctx, snapshotID, filePath, output)
}

func (c *rusticClient) Stats(ctx context.Context) (*restic.RepoStats, error) {
	return c.repo.Stats(ctx)
}

func (c *rusticClient) AddTags(ctx context.Context, snapshotIDs, tags []string) error {
	return c.repo.AddTags(ctx, snapshotIDs, tags)
}

func (c *rusticClient) Unlock(ctx context.Context) error {
	return nil
}

func (c *rusticClient) GenericCommand(ctx context.Context, args []string) error {
	return c.repo.GenericCommand(ctx, args)
}
