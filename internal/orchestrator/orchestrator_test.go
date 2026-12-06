package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"google.golang.org/protobuf/proto"
)

func TestAutoInitializeRepos(t *testing.T) {
	t.Parallel()

	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  4,
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id:  "test",
						Uri: t.TempDir(),
						Flags: []string{
							"--no-cache",
							"--insecure-no-password",
						},
						AutoInitialize: true,
					},
				},
			},
		},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	_, err = NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}

	if err != nil {
		t.Fatalf("failed to construct orchestrator: %v", err)
	}

	newConfig, _ := configMgr.Get()

	if newConfig.Repos[0].Guid == "" {
		t.Fatalf("expected repo guid to be set")
	}
	if newConfig.Repos[0].AutoInitialize {
		t.Fatalf("expected repo auto-initialize to be false")
	}
}

func TestRefreshConfigInvalidatesCachedRepoOrchestrator(t *testing.T) {
	t.Parallel()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	oldURI := t.TempDir()
	newURI := t.TempDir()

	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  4,
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id:       "repo1",
						Guid:     guid,
						Uri:      oldURI,
						Password: "test",
						Flags:    []string{"--no-cache"},
					},
				},
			},
		},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	orch, err := NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}

	oldOrch, err := orch.GetRepoOrchestrator("repo1")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(old) error = %v", err)
	}
	if oldOrch.Config().GetUri() != oldURI {
		t.Fatalf("expected initial URI %q, got %q", oldURI, oldOrch.Config().GetUri())
	}

	if err := configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		updated := proto.Clone(cfg).(*v1.Config)
		updated.Repos[0].Uri = newURI
		return updated, nil
	}); err != nil {
		t.Fatalf("configMgr.Transform() error = %v", err)
	}

	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig() error = %v", err)
	}

	newOrch, err := orch.GetRepoOrchestrator("repo1")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(new) error = %v", err)
	}
	if newOrch == oldOrch {
		t.Fatalf("expected RefreshConfig to evict cached RepoOrchestrator")
	}
	if newOrch.Config().GetUri() != newURI {
		t.Fatalf("expected refreshed URI %q, got %q", newURI, newOrch.Config().GetUri())
	}
}

func TestAutoInitializeReposPartialFailurePersistsSuccess(t *testing.T) {
	t.Parallel()

	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id:             "repo-ok",
						Uri:            t.TempDir(),
						Flags:          []string{"--no-cache", "--insecure-no-password"},
						AutoInitialize: true,
					},
					{
						Id:             "repo-bad",
						Uri:            t.TempDir(),
						Flags:          []string{`--broken "unclosed`},
						AutoInitialize: true,
					},
				},
			},
		},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	if _, err := NewOrchestrator(resticBin, configMgr, nil, nil); err == nil {
		t.Fatalf("expected NewOrchestrator to fail when second repo fails to auto-initialize")
	}

	updated, err := configMgr.Get()
	if err != nil {
		t.Fatalf("configMgr.Get(): %v", err)
	}
	repoOK := config.FindRepo(updated, "repo-ok")
	if repoOK == nil || repoOK.Guid == "" {
		t.Fatalf("expected repo-ok GUID to be persisted despite repo-bad failure")
	}
	if repoOK.AutoInitialize {
		t.Fatalf("expected repo-ok AutoInitialize=false to be persisted despite repo-bad failure")
	}
	repoBad := config.FindRepo(updated, "repo-bad")
	if repoBad == nil || !repoBad.AutoInitialize {
		t.Fatalf("expected failed repo-bad AutoInitialize to remain true")
	}
}

func TestRetryTaskLockedUpdatesUnixTimeStartMs(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}
	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)

	initialRunAt := time.Unix(1_000, 0)
	op := &v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          repo1.Id,
		RepoGuid:        repo1.Guid,
		PlanId:          tasks.PlanForSystemTasks,
		Status:          v1.OperationStatus_STATUS_PENDING,
		UnixTimeStartMs: initialRunAt.UnixMilli(),
		Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
	}
	if err := opLog.Add(op); err != nil {
		t.Fatalf("opLog.Add: %v", err)
	}
	originalOp := proto.Clone(op).(*v1.Operation)

	stc := stContainer{
		ScheduledTask: tasks.ScheduledTask{
			Task:  tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true),
			RunAt: initialRunAt,
			Op:    op,
		},
		priority: tasks.TaskPriorityCheck,
	}

	delay := 30 * time.Second
	before := time.Now()
	orch.scheduleMu.Lock()
	orch.retryTaskLocked(&stc, &tasks.TaskRetryError{
		Err:     errors.New("transient"),
		Backoff: func(int) time.Duration { return delay },
	}, originalOp)
	orch.scheduleMu.Unlock()

	stored, err := opLog.Get(op.Id)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if stored.UnixTimeStartMs != stc.RunAt.UnixMilli() {
		t.Fatalf("expected UnixTimeStartMs (%d) == RunAt.UnixMilli() (%d)", stored.UnixTimeStartMs, stc.RunAt.UnixMilli())
	}
	if stored.UnixTimeStartMs < before.Add(delay).UnixMilli() {
		t.Fatalf("expected UnixTimeStartMs >= %d, got %d", before.Add(delay).UnixMilli(), stored.UnixTimeStartMs)
	}
}

func TestTaskRunnerExecuteHooksUsesLiveConfig(t *testing.T) {
	t.Parallel()

	var hitOld, hitNew atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/old/start":
			hitOld.Add(1)
		case "/new/start":
			hitNew.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos: []*v1.Repo{
			{
				Id:   "repo1",
				Guid: guid,
				Uri:  t.TempDir(),
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/old"},
						},
					},
				},
			},
		},
	}
	orch, cfgMgr, _ := newTestOrchestratorWithOpLog(t, cfg)

	task := tasks.NewCheckTask(cfg.Repos[0], tasks.PlanForSystemTasks, true)
	runner := newTaskRunnerImpl(orch, task, nil)

	// Update orchestrator config AFTER runner was created.
	newCfg := proto.Clone(cfg).(*v1.Config)
	newCfg.Repos[0].Hooks[0].GetActionHealthchecks().WebhookUrl = srv.URL + "/new"
	newCfg.Modno++
	if err := cfgMgr.Update(newCfg); err != nil {
		t.Fatalf("cfgMgr.Update: %v", err)
	}
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig: %v", err)
	}

	if err := runner.ExecuteHooks(context.Background(), []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START}, tasks.HookVars{}); err != nil {
		t.Fatalf("ExecuteHooks: %v", err)
	}
	if hitOld.Load() != 0 || hitNew.Load() != 1 {
		t.Fatalf("expected live config hook (/new) to run once and /old 0 times; got old=%d new=%d", hitOld.Load(), hitNew.Load())
	}
}

func TestRescheduleOnClockJumpWithNilConfigIsNoop(t *testing.T) {
	t.Parallel()

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	orch := &Orchestrator{OpLog: opLog}
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump with nil config returned error: %v", err)
	}
}

func TestForgetSnapshotRunTaskDeletesOpWithoutError(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	fakeRestic := filepath.Join(t.TempDir(), "restic")
	script := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}
	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)
	orch.resticBin = fakeRestic

	st, err := orch.CreateUnscheduledTask(
		tasks.NewOneoffForgetSnapshotTask(repo1, "plan1", 1, time.Now(), "deadbeef"),
		tasks.TaskPriorityInteractive,
		time.Now(),
	)
	if err != nil {
		t.Fatalf("CreateUnscheduledTask: %v", err)
	}
	if err := orch.RunTask(context.Background(), st); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if _, err := opLog.Get(st.Op.Id); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("expected forget_snapshot op %d to be deleted from oplog, got err=%v", st.Op.Id, err)
	}
}
