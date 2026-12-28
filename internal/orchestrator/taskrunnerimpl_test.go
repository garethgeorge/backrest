package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

type stubBackupPathResolver struct {
	paths    []string
	warnings []string
	err      error
}

func (s *stubBackupPathResolver) ResolveBackupPaths(_ context.Context, _ *v1.Plan) ([]string, []string, error) {
	return s.paths, s.warnings, s.err
}

func TestTaskRunnerImplOperationsAndFallbacks(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	makeCfg := func() *v1.Config {
		return proto.Clone(cfg).(*v1.Config)
	}

	t.Run("CreateOperation, GetOperation, UpdateOperation backfill InstanceId", func(t *testing.T) {
		t.Parallel()
		orch, _, _ := newTestOrchestratorWithOpLog(t, makeCfg())
		runner := newTaskRunnerImpl(orch, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), nil)

		opBlank := &v1.Operation{
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: 1000,
			Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		}
		opPreset := &v1.Operation{
			InstanceId:      "remote-inst",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: 2000,
			Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		}
		if err := runner.CreateOperation(opBlank, opPreset); err != nil {
			t.Fatalf("CreateOperation: %v", err)
		}
		if opBlank.InstanceId != "inst1" {
			t.Fatalf("opBlank.InstanceId = %q, want inst1", opBlank.InstanceId)
		}
		if opPreset.InstanceId != "remote-inst" {
			t.Fatalf("opPreset.InstanceId = %q, want remote-inst", opPreset.InstanceId)
		}

		got, err := runner.GetOperation(opBlank.Id)
		if err != nil || got.Id != opBlank.Id {
			t.Fatalf("GetOperation(%d) = (%+v, %v)", opBlank.Id, got, err)
		}

		got.InstanceId = ""
		got.Status = v1.OperationStatus_STATUS_SUCCESS
		if err := runner.UpdateOperation(got); err != nil {
			t.Fatalf("UpdateOperation: %v", err)
		}
		updated, err := runner.GetOperation(opBlank.Id)
		if err != nil {
			t.Fatalf("GetOperation after update: %v", err)
		}
		if updated.InstanceId != "inst1" || updated.Status != v1.OperationStatus_STATUS_SUCCESS {
			t.Fatalf("updated = (%q, %v), want (inst1, STATUS_SUCCESS)", updated.InstanceId, updated.Status)
		}
	})

	t.Run("LogrefWriter creates and persists log data", func(t *testing.T) {
		t.Parallel()
		orch, _, _ := newTestOrchestratorWithOpLog(t, makeCfg())
		ls, err := logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewLogStore: %v", err)
		}
		t.Cleanup(func() { _ = ls.Close() })
		orch.logStore = ls

		op := &v1.Operation{Id: 77}
		runner := newTaskRunnerImpl(orch, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), op)
		id, w, err := runner.LogrefWriter()
		if err != nil || id == "" {
			t.Fatalf("LogrefWriter = (%q, %v)", id, err)
		}
		if _, err := w.Write([]byte("check output")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		data, err := ls.Open(id)
		if err != nil {
			t.Fatalf("Open(%q): %v", id, err)
		}
		defer data.Close()
		buf := make([]byte, 32)
		n, _ := data.Read(buf)
		if string(buf[:n]) != "check output" {
			t.Fatalf("log content = %q, want %q", string(buf[:n]), "check output")
		}
	})

	t.Run("GetRepo falls back to task repo when removed from config", func(t *testing.T) {
		t.Parallel()
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1"})
		runner := newTaskRunnerImpl(orch, tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), nil)

		got, err := runner.GetRepo(repo1.Id)
		if err != nil || got.Guid != repo1.Guid {
			t.Fatalf("GetRepo(%q) = (%+v, %v), want fallback repo", repo1.Id, got, err)
		}
		if _, err := runner.GetRepo("other-missing"); !errors.Is(err, ErrRepoNotFound) {
			t.Fatalf("GetRepo(other-missing) = %v, want ErrRepoNotFound", err)
		}
	})

	t.Run("ResolveBackupPaths uses WithBackupPathResolver when configured", func(t *testing.T) {
		t.Parallel()
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: makeCfg()}}
		customReg := types.DefaultRegistry().Clone()
		resolver := &stubBackupPathResolver{paths: []string{"/resolved"}, warnings: []string{"warn1"}}
		orch, err := NewOrchestrator("", cfgMgr, opLog, nil, WithBackupPathResolver(resolver), WithHookRegistry(customReg))
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}
		if orch.hookRegistry != customReg {
			t.Fatal("WithHookRegistry did not configure hookRegistry")
		}
		runner := newTaskRunnerImpl(orch, tasks.NewScheduledBackupTask(repo1, plan1), nil)
		paths, warnings, err := runner.ResolveBackupPaths(context.Background(), plan1)
		if err != nil || len(paths) != 1 || paths[0] != "/resolved" || len(warnings) != 1 || warnings[0] != "warn1" {
			t.Fatalf("ResolveBackupPaths = (%v, %v, %v)", paths, warnings, err)
		}
	})
}

func TestOrchestratorLookupsScrubAndRuntimeEvents(t *testing.T) {
	t.Parallel()

	t.Run("GetRepoByGUID found and not found", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}})

		got, err := orch.GetRepoByGUID(repo1.Guid)
		if err != nil || got.Id != repo1.Id {
			t.Fatalf("GetRepoByGUID = (%+v, %v), want %q", got, err, repo1.Id)
		}
		if _, err := orch.GetRepoByGUID(strings.Repeat("f", 64)); !errors.Is(err, ErrRepoNotFound) {
			t.Fatalf("GetRepoByGUID(missing) = %v, want ErrRepoNotFound", err)
		}
	})

	t.Run("scrubIncompleteOps deletes pending/cancelled/unknown and marks in-progress error", func(t *testing.T) {
		t.Parallel()
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		repo1 := makeTestRepo(t, "repo1")

		staleStatuses := []v1.OperationStatus{
			v1.OperationStatus_STATUS_PENDING,
			v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
			v1.OperationStatus_STATUS_USER_CANCELLED,
			v1.OperationStatus_STATUS_UNKNOWN,
		}
		var staleIDs []int64
		for _, st := range staleStatuses {
			op := &v1.Operation{
				InstanceId: "inst1", RepoId: repo1.Id, RepoGuid: repo1.Guid, PlanId: "plan1",
				Status: st, UnixTimeStartMs: 1000, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
			}
			if err := opLog.Add(op); err != nil {
				t.Fatal(err)
			}
			staleIDs = append(staleIDs, op.Id)
		}
		inProg := &v1.Operation{
			InstanceId: "inst1", RepoId: repo1.Id, RepoGuid: repo1.Guid, PlanId: "plan1",
			Status: v1.OperationStatus_STATUS_INPROGRESS, UnixTimeStartMs: 12345,
			Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}
		if err := opLog.Add(inProg); err != nil {
			t.Fatal(err)
		}

		incompleteRepos, err := scrubIncompleteOps(opLog)
		if err != nil {
			t.Fatalf("scrubIncompleteOps: %v", err)
		}
		if len(incompleteRepos) != 1 || incompleteRepos[0] != repo1.Id {
			t.Fatalf("incompleteRepos = %v, want [%s]", incompleteRepos, repo1.Id)
		}
		for _, id := range staleIDs {
			if _, err := opLog.Get(id); !errors.Is(err, oplog.ErrNotExist) {
				t.Fatalf("expected stale op %d deleted, got err=%v", id, err)
			}
		}
		gotInProg, err := opLog.Get(inProg.Id)
		if err != nil || gotInProg.Status != v1.OperationStatus_STATUS_ERROR || gotInProg.UnixTimeEndMs != 12345 {
			t.Fatalf("in-progress op after scrub = (%+v, %v)", gotInProg, err)
		}
	})

	t.Run("scheduleUnlockForRepos skips missing repo and schedules valid repo", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}})
		orch.queue.Reset()

		orch.scheduleUnlockForRepos([]string{"deleted-repo", repo1.Id})
		queued := orch.queue.GetAll()
		if len(queued) != 1 || queued[0].Task.RepoID() != repo1.Id {
			t.Fatalf("expected 1 unlock task for %q, got %+v", repo1.Id, queued)
		}
	})

	t.Run("applyConfig emits OnRuntimeStateChange when pruning paused plan", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		})
		if _, err := orch.PausePlan("plan1", time.Hour); err != nil {
			t.Fatalf("PausePlan: %v", err)
		}

		ch := orch.OnRuntimeStateChange.SubscribeWithCapacity(1)
		defer orch.OnRuntimeStateChange.Unsubscribe(ch)

		if err := orch.applyConfig(&v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}); err != nil {
			t.Fatalf("applyConfig: %v", err)
		}
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("expected OnRuntimeStateChange emission when paused plan removed")
		}
	})
}
