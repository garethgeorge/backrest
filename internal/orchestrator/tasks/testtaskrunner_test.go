package tasks

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
)

type testTaskRunner struct {
	config *v1.Config
	oplog  *oplog.OpLog

	// Configurable for Run() testing
	orchestrator       RepoOrchestrator
	backupPathResolver BackupPathResolver
	flowSteps          []Task
	addFlowStepErr     error
	reportedOutcomes   []ScopeResult
	scheduledTasks     []scheduledTaskCall
	commitRepoGUIDFn   func(repoID, uri, guid string) (*v1.Repo, bool, error)
	queryOpsErr        error
	updateOpErr        error
	scheduleTaskErr    error
	logrefWriterErr    error
	writerCloseErr     error
}

type scheduledTaskCall struct {
	Task     Task
	Priority int
}

var (
	_ TaskRunner      = &testTaskRunner{}
	_ ScheduleContext = &testTaskRunner{}
)

func newTestTaskRunner(_ testing.TB, config *v1.Config, oplog *oplog.OpLog) *testTaskRunner {
	return &testTaskRunner{
		config: config,
		oplog:  oplog,
	}
}

func (t *testTaskRunner) InstanceID() string {
	return t.config.Instance
}

func (t *testTaskRunner) PlanPausedUntil(string) time.Time {
	return time.Time{}
}

func (t *testTaskRunner) RescheduleAfter() time.Time {
	return time.Time{}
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

func (t *testTaskRunner) AddFlowStep(task Task) error {
	if t.addFlowStepErr != nil {
		return t.addFlowStepErr
	}
	t.flowSteps = append(t.flowSteps, task)
	return nil
}

func (t *testTaskRunner) ReportOutcome(result ScopeResult) {
	t.reportedOutcomes = append(t.reportedOutcomes, result)
}

func (t *testTaskRunner) mergedOutcome() (ScopeResult, HookVars) {
	var merged ScopeResult
	var hv HookVars
	for _, r := range t.reportedOutcomes {
		merged.Merge(r)
		if r.ExtraVars != nil {
			r.ExtraVars(&hv)
		}
	}
	return merged, hv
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

func (t *testTaskRunner) RepoOrchestratorFor(repo *v1.Repo) (RepoOrchestrator, error) {
	if repo == nil {
		return nil, errors.New("repo is nil")
	}
	return t.GetRepoOrchestrator(repo.GetId())
}

func (t *testTaskRunner) CommitRepoGUID(repoID, uri, guid string) (*v1.Repo, bool, error) {
	if t.commitRepoGUIDFn != nil {
		return t.commitRepoGUIDFn(repoID, uri, guid)
	}
	return nil, false, nil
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
