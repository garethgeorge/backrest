package repo

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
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
		opts = append(opts, rustic.WithEnv(e))
	}

	uri := repoConfig.GetUri()

	flags, err := parseRepoFlags(repoConfig.GetFlags(), repoConfig.GetId())
	if err != nil {
		return nil, err
	}
	if len(flags) > 0 {
		opts = append(opts, rustic.WithFlags(flags...))
	}

	extraOpts, err := resolveCommandPrefix(repoConfig.GetCommandPrefix())
	if err != nil {
		return nil, fmt.Errorf("resolve command prefix: %w", err)
	}
	opts = append(opts, extraOpts...)

	return &rusticClient{
		repo: rustic.NewRepo(rusticPath, uri, opts...),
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

func (c *rusticClient) Exists(ctx context.Context, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.Exists(ctx, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Config(ctx context.Context, opts ...Option) (restic.RepoConfig, error) {
	o := ResolveOptions(opts...)
	return c.repo.Config(ctx, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Init(ctx context.Context, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.Init(ctx, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Snapshots(ctx context.Context, opts ...Option) ([]*restic.Snapshot, error) {
	o := ResolveOptions(opts...)
	var rusticOpts []rustic.GenericOption
	if len(o.Tags) > 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--filter-tags", strings.Join(o.Tags, ",")))
	}
	rusticOpts = append(rusticOpts, passthroughGenericOpts(o)...)
	return c.repo.Snapshots(ctx, rusticOpts...)
}

func (c *rusticClient) Backup(ctx context.Context, paths []string, progressCallback func(*restic.BackupProgressEntry), opts ...Option) (*restic.BackupProgressEntry, error) {
	o := ResolveOptions(opts...)
	var rusticOpts []rustic.GenericOption
	if o.ExcludeCaches {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--exclude-if-present", "CACHEDIR.TAG"))
	}
	for _, tag := range o.Tags {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--tag", tag))
	}
	// To rustic a glob without "!" means "include only": once one is given, files
	// matching no glob are skipped. A negated exclude becomes such a glob, so
	// include everything first and let the later globs override that.
	isNegated := func(pattern string) bool { return strings.HasPrefix(pattern, "!") }
	if slices.ContainsFunc(o.Excludes, isNegated) || slices.ContainsFunc(o.Iexcludes, isNegated) {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--glob", "**"))
	}
	for _, exc := range o.Excludes {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--glob", negateGlobPattern(exc)))
	}
	for _, iexc := range o.Iexcludes {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--iglob", negateGlobPattern(iexc)))
	}
	if o.ParentSnapshot != "" {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--parent", o.ParentSnapshot))
	}
	if o.DryRun {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--dry-run", "--log-level", "debug"))
	}
	rusticOpts = append(rusticOpts, passthroughGenericOpts(o)...)
	return c.repo.Backup(ctx, paths, progressCallback, rusticOpts...)
}

func negateGlobPattern(pattern string) string {
	if strings.HasPrefix(pattern, "!") {
		return pattern[1:]
	}
	return "!" + pattern
}

func (c *rusticClient) ListDirectory(ctx context.Context, snapshotID, dirPath string, opts ...Option) ([]*restic.LsEntry, error) {
	o := ResolveOptions(opts...)
	_, entries, err := c.repo.ListDirectory(ctx, snapshotID, dirPath, passthroughGenericOpts(o)...)
	return entries, err
}

func (c *rusticClient) Diff(ctx context.Context, snapshotA, snapshotB string, onChange func(restic.DiffChange), opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.Diff(ctx, snapshotA, snapshotB, onChange, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Forget(ctx context.Context, policy *restic.RetentionPolicy, opts ...Option) (*restic.ForgetResult, error) {
	o := ResolveOptions(opts...)
	var rusticOpts []rustic.GenericOption
	if len(o.Tags) > 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--filter-tags", strings.Join(o.Tags, ",")))
	}
	if o.GroupBy != nil {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--group-by", *o.GroupBy))
	}
	rusticOpts = append(rusticOpts, passthroughGenericOpts(o)...)
	return c.repo.Forget(ctx, policy, rusticOpts...)
}

func (c *rusticClient) ForgetSnapshot(ctx context.Context, snapshotID string, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.ForgetSnapshot(ctx, snapshotID, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Prune(ctx context.Context, output io.Writer, opts ...Option) error {
	o := ResolveOptions(opts...)
	var rusticOpts []rustic.GenericOption
	if o.MaxUnusedBytes != 0 {
		rusticOpts = append(rusticOpts, rustic.WithFlags("--max-unused", fmt.Sprintf("%dB", o.MaxUnusedBytes)))
	} else {
		// rustic's LimitOption::Percentage only accepts integer percentages.
		pct := int64(math.Round(o.MaxUnusedPercent))
		if pct < 0 {
			pct = 0
		}
		rusticOpts = append(rusticOpts, rustic.WithFlags("--max-unused", fmt.Sprintf("%d%%", pct)))
	}
	rusticOpts = append(rusticOpts, passthroughGenericOpts(o)...)
	return c.repo.Prune(ctx, output, rusticOpts...)
}

func (c *rusticClient) Check(ctx context.Context, output io.Writer, opts ...Option) error {
	o := ResolveOptions(opts...)
	var rusticOpts []rustic.GenericOption
	if o.ReadDataSubsetPercent > 0 {
		// rustic's clap definition requires --read-data alongside --read-data-subset.
		rusticOpts = append(rusticOpts, rustic.WithFlags("--read-data", fmt.Sprintf("--read-data-subset=%.4f%%", o.ReadDataSubsetPercent)))
	}
	rusticOpts = append(rusticOpts, passthroughGenericOpts(o)...)
	return c.repo.Check(ctx, output, rusticOpts...)
}

func (c *rusticClient) Restore(ctx context.Context, snapshotID, target string, progressCallback func(*restic.RestoreProgressEntry), opts ...Option) (*restic.RestoreProgressEntry, error) {
	o := ResolveOptions(opts...)
	normPath := strings.Trim(strings.ReplaceAll(o.SnapshotPath, "\\", "/"), "/")
	snapSpec := snapshotID
	dest := target
	if normPath != "" {
		if err := os.MkdirAll(target, 0755); err != nil {
			return nil, fmt.Errorf("create restore target directory %q: %w", target, err)
		}
		snapSpec = snapshotID + ":" + normPath
		dest = filepath.Join(target, path.Base(normPath))
	}
	return c.repo.Restore(ctx, snapSpec, dest, progressCallback, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Dump(ctx context.Context, snapshotID, filePath string, output io.Writer, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.Dump(ctx, snapshotID, filePath, output, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Stats(ctx context.Context, opts ...Option) (*restic.RepoStats, error) {
	o := ResolveOptions(opts...)
	return c.repo.Stats(ctx, passthroughGenericOpts(o)...)
}

func (c *rusticClient) AddTags(ctx context.Context, snapshotIDs, tags []string, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.AddTags(ctx, snapshotIDs, tags, passthroughGenericOpts(o)...)
}

func (c *rusticClient) Unlock(ctx context.Context, opts ...Option) error {
	return nil
}

func (c *rusticClient) GenericCommand(ctx context.Context, args []string, opts ...Option) error {
	o := ResolveOptions(opts...)
	return c.repo.GenericCommand(ctx, args, passthroughGenericOpts(o)...)
}
