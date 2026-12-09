package tasks

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// fakeRepoOrchestrator is a test double for the RepoOrchestrator interface.
// Each method returns the corresponding configured result/error fields.
type fakeRepoOrchestrator struct {
	unlockErr error

	backupResult *restic.BackupProgressEntry
	backupErr    error
	onBackup     func(plan *v1.Plan, paths []string)

	forgetResult []*v1.ResticSnapshot
	forgetErr    error

	forgetSnapshotErr error

	pruneErr error
	checkErr error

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

func (f *fakeRepoOrchestrator) Backup(ctx context.Context, plan *v1.Plan, paths []string, dryRun bool, cb func(event *restic.BackupProgressEntry)) (*restic.BackupProgressEntry, error) {
	if f.onBackup != nil {
		f.onBackup(plan, paths)
	}
	if cb != nil && f.backupResult != nil {
		cb(f.backupResult)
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
	return f.pruneErr
}

func (f *fakeRepoOrchestrator) Check(ctx context.Context, output io.Writer) error {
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

type testTaskRunner struct {
	config *v1.Config
	oplog  *oplog.OpLog

	// Configurable for Run() testing
	orchestrator       RepoOrchestrator
	backupPathResolver BackupPathResolver
	hookCalls          []hookCall
	scheduledTasks     []scheduledTaskCall
	onExecuteHooks     func(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error
	queryOpsErr        error
	updateOpErr        error
	scheduleTaskErr    error
	logrefWriterErr    error
	writerCloseErr     error
}

type hookCall struct {
	Events []v1.Hook_Condition
	Vars   HookVars
}

type scheduledTaskCall struct {
	Task     Task
	Priority int
}

var _ TaskRunner = &testTaskRunner{}

func newTestTaskRunner(_ testing.TB, config *v1.Config, oplog *oplog.OpLog) *testTaskRunner {
	return &testTaskRunner{
		config: config,
		oplog:  oplog,
	}
}

func (t *testTaskRunner) InstanceID() string {
	return t.config.Instance
}

func (t *testTaskRunner) GetOperation(id int64) (*v1.Operation, error) {
	return t.oplog.Get(id)
}

func (t *testTaskRunner) CreateOperation(op ...*v1.Operation) error {
	for _, o := range op {
		if o.InstanceId != "" {
			continue
		}
		o.InstanceId = t.InstanceID()
	}
	return t.oplog.Add(op...)
}

func (t *testTaskRunner) UpdateOperation(op ...*v1.Operation) error {
	if t.updateOpErr != nil {
		return t.updateOpErr
	}
	for _, o := range op {
		if o.InstanceId != "" {
			continue
		}
		o.InstanceId = t.InstanceID()
	}
	return t.oplog.Update(op...)
}

func (t *testTaskRunner) DeleteOperation(id ...int64) error {
	return t.oplog.Delete(id...)
}

func (t *testTaskRunner) ExecuteHooks(ctx context.Context, events []v1.Hook_Condition, vars HookVars) error {
	t.hookCalls = append(t.hookCalls, hookCall{Events: events, Vars: vars})
	if t.onExecuteHooks != nil {
		return t.onExecuteHooks(ctx, events, vars)
	}
	return nil
}

func (t *testTaskRunner) QueryOperations(q oplog.Query, fn func(*v1.Operation) error) error {
	if t.queryOpsErr != nil {
		return t.queryOpsErr
	}
	return t.oplog.Query(q, fn)
}

func (t *testTaskRunner) GetRepo(repoID string) (*v1.Repo, error) {
	cfg := config.FindRepo(t.config, repoID)
	if cfg == nil {
		return nil, errors.New("repo not found")
	}
	return cfg, nil
}

func (t *testTaskRunner) GetPlan(planID string) (*v1.Plan, error) {
	cfg := config.FindPlan(t.config, planID)
	if cfg == nil {
		return nil, errors.New("plan not found")
	}
	return cfg, nil
}

func (t *testTaskRunner) GetRepoOrchestrator(repoID string) (RepoOrchestrator, error) {
	if t.orchestrator == nil {
		return nil, errors.New("no repo orchestrator configured")
	}
	return t.orchestrator, nil
}

func (t *testTaskRunner) ResolveBackupPaths(ctx context.Context, plan *v1.Plan) ([]string, []string, error) {
	if t.backupPathResolver == nil {
		return plan.GetPaths(), nil, nil
	}
	return t.backupPathResolver.ResolveBackupPaths(ctx, plan)
}

func (t *testTaskRunner) ScheduleTask(task Task, priority int) error {
	if t.scheduleTaskErr != nil {
		return t.scheduleTaskErr
	}
	t.scheduledTasks = append(t.scheduledTasks, scheduledTaskCall{Task: task, Priority: priority})
	return nil
}

func (t *testTaskRunner) Config() *v1.Config {
	return t.config
}

func (t *testTaskRunner) Logger(ctx context.Context) *zap.Logger {
	return zap.L()
}

type nopWriteCloser struct {
	io.Writer
	closeErr error
}

func (n nopWriteCloser) Close() error { return n.closeErr }

func (t *testTaskRunner) LogrefWriter() (id string, w io.WriteCloser, err error) {
	if t.logrefWriterErr != nil {
		return "", nil, t.logrefWriterErr
	}
	return "test-logref", &nopWriteCloser{Writer: io.Discard, closeErr: t.writerCloseErr}, nil
}

func newTestConfig(repo *v1.Repo, plans ...*v1.Plan) *v1.Config {
	return &v1.Config{
		Instance: "test-instance",
		Repos:    []*v1.Repo{repo},
		Plans:    plans,
	}
}

func setupTestRunner(t *testing.T, cfg *v1.Config, fake *fakeRepoOrchestrator) *testTaskRunner {
	t.Helper()
	opstore, err := sqlitestore.NewMemorySqliteStore(t)
	require.NoError(t, err)
	ol, err := oplog.NewOpLog(opstore)
	require.NoError(t, err)
	runner := newTestTaskRunner(t, cfg, ol)
	if fake != nil {
		runner.orchestrator = fake
	}
	return runner
}

func nextAndCreate(t *testing.T, task Task, runner *testTaskRunner) ScheduledTask {
	t.Helper()
	st, err := task.Next(time.Now(), runner)
	require.NoError(t, err)
	st.Task = task
	if st.Op != nil {
		// Populate fields the orchestrator normally sets before storing.
		if st.Op.RepoId == "" && task.Repo() != nil {
			st.Op.RepoId = task.Repo().Id
		}
		if st.Op.RepoGuid == "" && task.Repo() != nil {
			st.Op.RepoGuid = task.Repo().Guid
		}
		if st.Op.PlanId == "" {
			st.Op.PlanId = task.PlanID()
		}
		if st.Op.InstanceId == "" {
			st.Op.InstanceId = runner.InstanceID()
		}
		if st.Op.FlowId == 0 {
			st.Op.FlowId = 1
		}
		if st.Op.UnixTimeStartMs == 0 {
			st.Op.UnixTimeStartMs = time.Now().UnixMilli()
		}
		require.NoError(t, runner.CreateOperation(st.Op))
	}
	return st
}

func hookContains(calls []hookCall, cond v1.Hook_Condition) bool {
	for _, c := range calls {
		for _, e := range c.Events {
			if e == cond {
				return true
			}
		}
	}
	return false
}

func countConditionCalls(calls []hookCall, cond v1.Hook_Condition) int {
	count := 0
	for _, c := range calls {
		if slices.Contains(c.Events, cond) {
			count++
		}
	}
	return count
}

func findCallForCondition(calls []hookCall, cond v1.Hook_Condition) (hookCall, bool) {
	for _, c := range calls {
		if slices.Contains(c.Events, cond) {
			return c, true
		}
	}
	return hookCall{}, false
}

const testSnapshotID = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
