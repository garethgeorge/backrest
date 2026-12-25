package repo

import (
	"context"
	"slices"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

// backupRecorder records the options passed to Backup without running a backup binary.
type backupRecorder struct {
	RepoClient
	opts CommandOpts
}

func (b *backupRecorder) Snapshots(ctx context.Context, opts ...Option) ([]*restic.Snapshot, error) {
	return nil, nil
}

func (b *backupRecorder) Backup(ctx context.Context, paths []string, progressCallback func(*restic.BackupProgressEntry), opts ...Option) (*restic.BackupProgressEntry, error) {
	b.opts = ResolveOptions(opts...)
	return &restic.BackupProgressEntry{MessageType: "summary"}, nil
}

func TestBackupSkipIfUnchanged(t *testing.T) {
	t.Parallel()

	tcs := []struct {
		name string
		plan *v1.Plan
		want []string
	}{
		{
			name: "unset",
			plan: &v1.Plan{Id: "test"},
		},
		{
			name: "set",
			plan: &v1.Plan{Id: "test", SkipIfUnchanged: true},
			want: []string{"--skip-if-unchanged"},
		},
		{
			name: "set and already in backup flags",
			plan: &v1.Plan{Id: "test", SkipIfUnchanged: true, BackupFlags: []string{"--skip-if-unchanged"}},
			want: []string{"--skip-if-unchanged"},
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			recorder := &backupRecorder{}
			orchestrator := &RepoOrchestrator{
				config:     configForTest,
				repoConfig: &v1.Repo{Id: "test"},
				repo:       recorder,
			}

			if _, err := orchestrator.Backup(context.Background(), tc.plan, nil, false, nil); err != nil {
				t.Fatalf("backup error: %v", err)
			}

			if !slices.Equal(recorder.opts.ExtraFlags, tc.want) {
				t.Fatalf("extra flags = %v, want %v", recorder.opts.ExtraFlags, tc.want)
			}
		})
	}
}
