package tasks

import (
	"context"
	"io"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/pkg/restic"
)

// fakeRepoOrchestrator is a test double for the RepoOrchestrator interface.
// Each method returns the corresponding configured result/error fields.
type fakeRepoOrchestrator struct {
	unlockErr    error
	unlockOutput string
	onUnlock     func(ctx context.Context) error
	existsErr    error
	onExists     func(ctx context.Context) error
	existsCalls  int
	initErr      error
	initOutput   string
	onInit       func(ctx context.Context, output io.Writer) error
	initCalls    int
	repoGUID     string
	guidErr      error

	backupProgress []*restic.BackupProgressEntry
	backupResult   *restic.BackupProgressEntry
	backupErr      error
	onBackup       func(plan *v1.Plan, paths []string)

	forgetResult []*v1.ResticSnapshot
	forgetErr    error

	forgetSnapshotErr error

	pruneErr    error
	pruneOutput string
	checkErr    error
	checkOutput string

	statsResult *v1.RepoStats
	statsErr    error

	restoreResult *v1.RestoreProgressEntry
	restoreErr    error

	snapshots    []*restic.Snapshot
	snapshotsErr error

	addTagsErr error

	runCommandErr error
}

var _ RepoOrchestrator = &fakeRepoOrchestrator{}

func (f *fakeRepoOrchestrator) UnlockIfAutoEnabled(ctx context.Context) error {
	return f.unlockErr
}

func (f *fakeRepoOrchestrator) Unlock(ctx context.Context, output io.Writer) error {
	if f.onUnlock != nil {
		return f.onUnlock(ctx)
	}
	if f.unlockOutput != "" && output != nil {
		if _, err := io.WriteString(output, f.unlockOutput); err != nil {
			return err
		}
	}
	return f.unlockErr
}

func (f *fakeRepoOrchestrator) Exists(ctx context.Context) error {
	f.existsCalls++
	if f.onExists != nil {
		return f.onExists(ctx)
	}
	return f.existsErr
}

func (f *fakeRepoOrchestrator) Init(ctx context.Context, output io.Writer) error {
	f.initCalls++
	if f.onInit != nil {
		return f.onInit(ctx, output)
	}
	if f.initOutput != "" && output != nil {
		if _, err := io.WriteString(output, f.initOutput); err != nil {
			return err
		}
	}
	return f.initErr
}

func (f *fakeRepoOrchestrator) RepoGUID() (string, error) {
	return f.repoGUID, f.guidErr
}

func (f *fakeRepoOrchestrator) Backup(ctx context.Context, plan *v1.Plan, paths []string, dryRun bool, cb func(event *restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error) {
	if f.onBackup != nil {
		f.onBackup(plan, paths)
	}
	if cb != nil {
		for _, entry := range f.backupProgress {
			cb(entry)
		}
		if f.backupResult != nil {
			cb(f.backupResult)
		}
	}
	return f.backupResult, f.backupErr
}

func (f *fakeRepoOrchestrator) Forget(ctx context.Context, policy *v1.RetentionPolicy, opts ...repo.Option) ([]*v1.ResticSnapshot, error) {
	return f.forgetResult, f.forgetErr
}

func (f *fakeRepoOrchestrator) ForgetSnapshot(ctx context.Context, snapshotId string) error {
	return f.forgetSnapshotErr
}

func (f *fakeRepoOrchestrator) Prune(ctx context.Context, output io.Writer) error {
	if f.pruneOutput != "" && output != nil {
		if _, err := io.WriteString(output, f.pruneOutput); err != nil {
			return err
		}
	}
	return f.pruneErr
}

func (f *fakeRepoOrchestrator) Check(ctx context.Context, output io.Writer) error {
	if f.checkOutput != "" && output != nil {
		if _, err := io.WriteString(output, f.checkOutput); err != nil {
			return err
		}
	}
	return f.checkErr
}

func (f *fakeRepoOrchestrator) Stats(ctx context.Context) (*v1.RepoStats, error) {
	return f.statsResult, f.statsErr
}

func (f *fakeRepoOrchestrator) Restore(ctx context.Context, snapshotId string, snapshotPath string, target string, cb func(event *v1.RestoreProgressEntry)) (*v1.RestoreProgressEntry, error) {
	if cb != nil && f.restoreResult != nil {
		cb(f.restoreResult)
	}
	return f.restoreResult, f.restoreErr
}

func (f *fakeRepoOrchestrator) Snapshots(ctx context.Context) ([]*restic.Snapshot, error) {
	return f.snapshots, f.snapshotsErr
}

func (f *fakeRepoOrchestrator) AddTags(ctx context.Context, snapshotIDs []string, tags []string) error {
	return f.addTagsErr
}

func (f *fakeRepoOrchestrator) RunCommand(ctx context.Context, command string, writer io.Writer) error {
	return f.runCommandErr
}
