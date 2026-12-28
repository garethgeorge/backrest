package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/garethgeorge/backrest/pkg/restic"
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
	if !newConfig.Repos[0].AutoInitialize {
		t.Fatalf("expected repo auto-initialize flag to stay true as a stateless setting")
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

	orch, err := NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("expected NewOrchestrator to succeed despite second repo failing to auto-initialize, got: %v", err)
	}

	applied := orch.Config()
	if config.FindRepo(applied, "repo-ok") == nil {
		t.Fatalf("expected repo-ok to be active in orchestrator config")
	}
	if config.FindRepo(applied, "repo-bad") != nil {
		t.Fatalf("expected pending repo-bad to be omitted from orchestrator config")
	}

	updated, err := configMgr.Get()
	if err != nil {
		t.Fatalf("configMgr.Get(): %v", err)
	}
	repoOK := config.FindRepo(updated, "repo-ok")
	if repoOK == nil || repoOK.Guid == "" {
		t.Fatalf("expected repo-ok GUID to be persisted despite repo-bad failure")
	}
	if !repoOK.AutoInitialize {
		t.Fatalf("expected repo-ok AutoInitialize=true to be preserved")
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
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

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

func TestAutoInitializeReposSkipsFailingRepo(t *testing.T) {
	t.Parallel()

	flags := []string{"--no-cache", "--insecure-no-password"}
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos: []*v1.Repo{
			// Stands in for a backend that is down: restic init fails on it.
			{Id: "broken", Uri: "nosuchbackend:repo", Flags: flags, AutoInitialize: true},
			{Id: "ok", Uri: t.TempDir(), Flags: flags, AutoInitialize: true},
		},
		Plans: []*v1.Plan{
			{Id: "plan-broken", Repo: "broken", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}}},
			{Id: "plan-ok", Repo: "ok", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}}},
		},
	}
	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{Config: cfg},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}

	orch, err := NewOrchestrator(resticBin, configMgr, opLog, nil)
	if err != nil {
		t.Fatalf("expected orchestrator to start despite a failing repo, got: %v", err)
	}

	newConfig, _ := configMgr.Get()
	broken, ok := newConfig.Repos[0], newConfig.Repos[1]
	if ok.Guid == "" || !ok.AutoInitialize {
		t.Fatalf("expected repo %q to be initialized with AutoInitialize preserved, got guid=%q autoInitialize=%v", ok.Id, ok.Guid, ok.AutoInitialize)
	}
	if broken.Guid != "" || !broken.AutoInitialize {
		t.Fatalf("expected repo %q to stay pending, got guid=%q autoInitialize=%v", broken.Id, broken.Guid, broken.AutoInitialize)
	}

	applied := orch.Config()
	if config.FindRepo(applied, "ok") == nil || config.FindPlan(applied, "plan-ok") == nil {
		t.Fatalf("expected initialized repo/plan to be present in applied config")
	}
	if config.FindRepo(applied, "broken") != nil || config.FindPlan(applied, "plan-broken") != nil {
		t.Fatalf("expected pending repo/plan to be excluded from applied config")
	}

	// Only plan-ok should have a scheduled backup task initially.
	hasQueuedBackup := func(o *Orchestrator, planID string) bool {
		for _, c := range o.taskQueue.GetAll() {
			if c.Task.Type() == tasks.TaskTypeBackup && c.Task.PlanID() == planID {
				return true
			}
		}
		return false
	}
	if !hasQueuedBackup(orch, "plan-ok") || hasQueuedBackup(orch, "plan-broken") {
		t.Fatalf("expected only plan-ok backup queued initially (ok=%v broken=%v)",
			hasQueuedBackup(orch, "plan-ok"), hasQueuedBackup(orch, "plan-broken"))
	}

	// Unrelated RefreshConfig while broken is still pending must succeed as a no-op.
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig while repo pending failed: %v", err)
	}

	// Simulate the pending repo becoming reachable on a subsequent startup.
	reachableDir := t.TempDir()
	if err := configMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos[0].Uri = reachableDir
		c.Modno++
		return c, nil
	}); err != nil {
		t.Fatalf("configMgr.Transform: %v", err)
	}

	restartedOpLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog(restarted): %v", err)
	}
	restarted, err := NewOrchestrator(resticBin, configMgr, restartedOpLog, nil)
	if err != nil {
		t.Fatalf("NewOrchestrator on recovery startup failed: %v", err)
	}
	recoveredConfig, _ := configMgr.Get()
	recoveredBroken := config.FindRepo(recoveredConfig, "broken")
	if recoveredBroken == nil || recoveredBroken.Guid == "" || !recoveredBroken.AutoInitialize {
		t.Fatalf("expected pending repo to initialize once reachable, got %+v", recoveredBroken)
	}
	if config.FindRepo(restarted.Config(), "broken") == nil || config.FindPlan(restarted.Config(), "plan-broken") == nil {
		t.Fatalf("expected recovered repo and plan in restarted orchestrator config")
	}

	// Verify RefreshConfig on the original orchestrator picks up the newly initialized repo and schedules its plan.
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig after pending repo initialized failed: %v", err)
	}
	if got := config.FindRepo(orch.Config(), "broken"); got == nil || got.Guid != recoveredBroken.Guid {
		t.Fatalf("expected RefreshConfig to pick up initialized repo with guid %q, got %+v", recoveredBroken.Guid, got)
	}
	if config.FindPlan(orch.Config(), "plan-broken") == nil {
		t.Fatalf("expected RefreshConfig to pick up plan-broken once repo was initialized")
	}
	if !hasQueuedBackup(orch, "plan-broken") {
		t.Fatalf("expected RefreshConfig to schedule backup task for newly initialized plan-broken")
	}
}

func TestPendingRepoWithoutAutoInitializeDoesNotInit(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	repoDir := t.TempDir()
	flags := []string{"--no-cache", "--insecure-no-password"}
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{Id: "uninitialized", Uri: repoDir, Flags: flags, AutoInitialize: false},
		},
		Plans: []*v1.Plan{
			{Id: "plan1", Repo: "uninitialized", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}}},
		},
	}
	configMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("expected NewOrchestrator to keep uninitialized repo pending without error, got: %v", err)
	}
	if config.FindRepo(orch.Config(), "uninitialized") != nil || config.FindPlan(orch.Config(), "plan1") != nil {
		t.Fatal("expected uninitialized repo and its plan to be excluded while pending")
	}

	// Verify restic init was NOT run against repoDir.
	r := restic.NewRepo(resticBin, repoDir, restic.WithFlags(flags...))
	if err := r.Exists(context.Background()); !errors.Is(err, restic.ErrRepoNotFound) {
		t.Fatalf("expected repoDir to remain uninitialized (ErrRepoNotFound), got: %v", err)
	}
}

func TestDiscoverExistingRepoWithoutAutoInitialize(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	repoDir := t.TempDir()
	flags := []string{"--no-cache", "--insecure-no-password"}
	preRepo := restic.NewRepo(resticBin, repoDir, restic.WithFlags(flags...))
	if err := preRepo.Init(context.Background()); err != nil {
		t.Fatalf("preRepo.Init: %v", err)
	}
	wantCfg, err := preRepo.Config(context.Background())
	if err != nil {
		t.Fatalf("preRepo.Config: %v", err)
	}
	wantGUID := cryptoutil.TruncateID(wantCfg.Id, cryptoutil.DefaultIDBits)

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{Id: "existing", Uri: repoDir, Flags: flags, AutoInitialize: false},
		},
	}
	configMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator(resticBin, configMgr, nil, nil)
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}

	got := config.FindRepo(orch.Config(), "existing")
	if got == nil || got.Guid != wantGUID || got.AutoInitialize {
		t.Fatalf("expected discovered repo guid=%q with AutoInitialize=false, got %+v", wantGUID, got)
	}
}

func TestBackgroundRepoReconcilerRetriesPendingRepo(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	repoDir := t.TempDir()
	flags := []string{"--no-cache", "--insecure-no-password"}
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{Id: "pending", Uri: repoDir, Flags: flags, AutoInitialize: false},
		},
		Plans: []*v1.Plan{
			{
				Id:       "plan-pending",
				Repo:     "pending",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}},
			},
		},
	}
	configMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	orch, err := NewOrchestrator(resticBin, configMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	orch.reconcileInitialBackoff = 50 * time.Millisecond

	if config.FindRepo(orch.Config(), "pending") != nil {
		t.Fatal("expected pending repo to initially be excluded")
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		orch.Run(ctx)
	}()
	defer func() {
		cancel()
		wg.Wait()
	}()

	// Externally initialize the repository while orchestrator is running.
	extRepo := restic.NewRepo(resticBin, repoDir, restic.WithFlags(flags...))
	if err := extRepo.Init(context.Background()); err != nil {
		t.Fatalf("extRepo.Init: %v", err)
	}

	testutil.Try(t, context.Background(), func() error {
		if config.FindRepo(orch.Config(), "pending") == nil {
			return errors.New("pending repo not active yet")
		}
		if config.FindPlan(orch.Config(), "plan-pending") == nil {
			return errors.New("plan-pending not active yet")
		}
		for _, c := range orch.taskQueue.GetAll() {
			if c.Task.Type() == tasks.TaskTypeBackup && c.Task.PlanID() == "plan-pending" {
				return nil
			}
		}
		return errors.New("backup task for plan-pending not scheduled yet")
	})
}

func TestExternalConfigInitialDiscoveryAndFailFastURIChange(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	dir := t.TempDir()
	repoDir1 := filepath.Join(dir, "repo1")
	repoDir2 := filepath.Join(dir, "repo2")
	if err := os.MkdirAll(repoDir1, 0755); err != nil {
		t.Fatal(err)
	}
	r := restic.NewRepo(resticBin, repoDir1, restic.WithFlags("--no-cache", "--insecure-no-password"))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("Init(%s): %v", repoDir1, err)
	}
	// Copy repoDir1 to repoDir2 so it has the exact same restic repository GUID.
	if err := copyDirForTest(repoDir1, repoDir2); err != nil {
		t.Fatalf("copyDirForTest: %v", err)
	}

	extPath := filepath.Join(dir, "external.json")
	cfgPath := filepath.Join(dir, "config.json")
	writeExt := func(uri, guid string) {
		t.Helper()
		guidField := ""
		if guid != "" {
			guidField = fmt.Sprintf(`, "guid": %q`, guid)
		}
		content := fmt.Sprintf(`{
			"instance": "inst",
			"repos": [{"id": "r1", "uri": %q%s, "flags": ["--no-cache", "--insecure-no-password"], "autoInitialize": true}]
		}`, uri, guidField)
		if err := os.WriteFile(extPath, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}

	writeExt(repoDir1, "")
	cfgMgr := &config.ConfigManager{
		Store: config.NewExternalConfigStore(&config.JsonFileStore{Path: cfgPath}, extPath),
	}
	if _, err := cfgMgr.Reload(); err != nil {
		t.Fatalf("Reload(dir1): %v", err)
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	guid1 := config.FindRepo(orch.Config(), "r1").Guid
	if guid1 == "" {
		t.Fatal("expected discovered GUID")
	}

	// Verify sparse runtime config on disk keeps discovered GUID and URI hash without writing declarative URI.
	diskCfg, err := (&config.JsonFileStore{Path: cfgPath}).Get()
	if err != nil {
		t.Fatalf("read disk config.json: %v", err)
	}
	if got := config.FindRepo(diskCfg, "r1"); got == nil || got.Guid != guid1 || got.Uri != "" {
		t.Fatalf("expected sparse repo with guid and empty uri on disk, got %+v", got)
	}

	// Changing URI without pinning guid must fail fast on reload and preserve active config.
	writeExt(repoDir2, "")
	if _, err := cfgMgr.Reload(); err == nil || !strings.Contains(err.Error(), guid1) {
		t.Fatalf("expected fail-fast URI change error referencing %q, got %v", guid1, err)
	}
	persisted, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Repos[0].Uri != repoDir1 || persisted.Repos[0].Guid != guid1 {
		t.Fatalf("expected repoDir1/guid1 retained on failed reload, got %+v", persisted.Repos[0])
	}

	// Pinning the discovered guid allows migrating the repository URI cleanly.
	writeExt(repoDir2, guid1)
	changed, err := cfgMgr.Reload()
	if err != nil || !changed {
		t.Fatalf("Reload(dir2 pinned): changed=%v err=%v", changed, err)
	}
	if err := orch.RefreshConfig(); err != nil {
		t.Fatal(err)
	}
	got := config.FindRepo(orch.Config(), "r1")
	if got == nil || got.Uri != repoDir2 || got.Guid != guid1 {
		t.Fatalf("expected URI updated to %q with pinned guid %q, got %+v", repoDir2, guid1, got)
	}
}

func TestOrchestratorPausePlan(t *testing.T) {
	t.Parallel()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	baseTime := time.Date(2025, 1, 1, 10, 15, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curTime := baseTime
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		defer clockMu.Unlock()
		curTime = ts
	}

	makeCfg := func(includeRemoved bool) *v1.Config {
		plans := []*v1.Plan{
			{
				Id:    "cron-plan",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			{
				Id:    "interval-last-run",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
					Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
			},
			{
				Id:    "interval-local",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
					Clock:    v1.Schedule_CLOCK_LOCAL,
				},
			},
		}
		if includeRemoved {
			plans = append(plans, &v1.Plan{
				Id:    "removed-plan",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			})
		}
		return &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "pause-test",
			Repos: []*v1.Repo{
				{
					Id:       "repo1",
					Guid:     guid,
					Uri:      t.TempDir(),
					Password: "test",
				},
			},
			Plans: plans,
		}
	}

	cfg := makeCfg(true)
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	// Seed a prior completed backup for interval-last-run at 09:00Z.
	if err := opLog.Add(&v1.Operation{
		InstanceId:      "pause-test",
		RepoId:          "repo1",
		RepoGuid:        guid,
		PlanId:          "interval-last-run",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: baseTime.Add(-75 * time.Minute).UnixMilli(),
		UnixTimeEndMs:   baseTime.Add(-75 * time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	orch, err := NewOrchestratorWithEngines(nil, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines: %v", err)
	}
	orch.now = getNow
	if err := orch.ScheduleDefaultTasks(cfg); err != nil {
		t.Fatalf("ScheduleDefaultTasks: %v", err)
	}

	pendingBackupRunAt := func(planID string) []time.Time {
		t.Helper()
		var times []time.Time
		if err := opLog.Query(oplog.Query{}.SetPlanID(planID), func(op *v1.Operation) error {
			if op.Status == v1.OperationStatus_STATUS_PENDING && op.GetOperationBackup() != nil {
				times = append(times, time.UnixMilli(op.UnixTimeStartMs).UTC())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return times
	}

	// Unknown plan must return ErrPlanNotFound.
	if _, err := orch.PausePlan("does-not-exist", time.Hour); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound for unknown plan, got %v", err)
	}

	// Initial cron backup is queued for 11:00Z.
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected initial cron pending run at 11:00Z, got %v", got)
	}

	// Pause cron-plan for 2 hours -> pausedUntil 12:15Z -> next cron tick is 13:00Z.
	state, err := orch.PausePlan("cron-plan", 2*time.Hour)
	if err != nil {
		t.Fatalf("PausePlan(cron-plan, 2h): %v", err)
	}
	wantPauseUntil := baseTime.Add(2 * time.Hour)
	if state.PausedPlansUntilMs["cron-plan"] != wantPauseUntil.UnixMilli() {
		t.Fatalf("expected paused_until_ms=%d, got %v", wantPauseUntil.UnixMilli(), state.PausedPlansUntilMs)
	}
	if state.ServerTimeMs != baseTime.UnixMilli() || state.ServerTimezone == "" {
		t.Fatalf("expected ServerTimeMs=%d and non-empty ServerTimezone, got %+v", baseTime.UnixMilli(), state)
	}
	rtState := orch.RuntimeState()
	if rtState.PausedPlansUntilMs["cron-plan"] != wantPauseUntil.UnixMilli() || rtState.ServerTimeMs != baseTime.UnixMilli() || rtState.ServerTimezone == "" {
		t.Fatalf("unexpected RuntimeState(): %+v", rtState)
	}
	// Check ServerTimezoneOffsetSeconds matches baseTime.Zone().
	_, wantOffset := baseTime.Zone()
	if rtState.ServerTimezoneOffsetSeconds != int32(wantOffset) {
		t.Fatalf("expected ServerTimezoneOffsetSeconds=%d, got %d", wantOffset, rtState.ServerTimezoneOffsetSeconds)
	}
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected paused cron pending run at 13:00Z, got %v", got)
	}

	// Manual one-off backup still schedules immediately while paused.
	cronPlan := config.FindPlan(cfg, "cron-plan")
	repoProto := config.FindRepo(cfg, "repo1")
	oneoffID, err := orch.ScheduleTask(tasks.NewOneoffBackupTask(repoProto, cronPlan, getNow(), false), tasks.TaskPriorityInteractive)
	if err != nil || oneoffID == 0 {
		t.Fatalf("expected one-off backup while paused to schedule, id=%d err=%v", oneoffID, err)
	}
	oneoffOp, err := opLog.Get(oneoffID)
	if err != nil || oneoffOp.UnixTimeStartMs != baseTime.UnixMilli() {
		t.Fatalf("expected one-off backup at %v, got %+v err=%v", baseTime, oneoffOp, err)
	}
	if err := orch.CancelOperation(oneoffID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation(oneoff): %v", err)
	}

	// Interval CLOCK_LAST_RUN_TIME (last ran 09:00Z -> due 10:00Z) paused 2h -> clamped to pausedUntil 12:15Z.
	if _, err := orch.PausePlan("interval-last-run", 2*time.Hour); err != nil {
		t.Fatalf("PausePlan(interval-last-run): %v", err)
	}
	if got := pendingBackupRunAt("interval-last-run"); len(got) != 1 || !got[0].Equal(wantPauseUntil) {
		t.Fatalf("expected interval-last-run pending run at %v, got %v", wantPauseUntil, got)
	}

	// Interval CLOCK_LOCAL paused 30m stays at 11:15Z (1h > 30m); paused 2h clamps to 12:15Z.
	if _, err := orch.PausePlan("interval-local", 30*time.Minute); err != nil {
		t.Fatalf("PausePlan(interval-local, 30m): %v", err)
	}
	if got := pendingBackupRunAt("interval-local"); len(got) != 1 || !got[0].Equal(baseTime.Add(time.Hour)) {
		t.Fatalf("expected interval-local pending run to remain 11:15Z, got %v", got)
	}
	if _, err := orch.PausePlan("interval-local", 2*time.Hour); err != nil {
		t.Fatalf("PausePlan(interval-local, 2h): %v", err)
	}
	if got := pendingBackupRunAt("interval-local"); len(got) != 1 || !got[0].Equal(wantPauseUntil) {
		t.Fatalf("expected interval-local pending run clamped to %v, got %v", wantPauseUntil, got)
	}

	// Config reload preserves active pause for surviving plan and prunes removed-plan.
	if _, err := orch.PausePlan("removed-plan", time.Hour); err != nil {
		t.Fatalf("PausePlan(removed-plan): %v", err)
	}
	if err := orch.applyConfig(makeCfg(false)); err != nil {
		t.Fatalf("applyConfig(without removed-plan): %v", err)
	}
	reloadedStates := orch.RuntimeState().PausedPlansUntilMs
	if _, ok := reloadedStates["removed-plan"]; ok {
		t.Fatalf("expected deleted plan pause to be pruned on reload, got %v", reloadedStates)
	}
	if reloadedStates["cron-plan"] != wantPauseUntil.UnixMilli() {
		t.Fatalf("expected cron-plan pause preserved across reload, got %v", reloadedStates)
	}

	// Resume clears pause and immediately restores 11:00Z tick.
	resumedState, err := orch.PausePlan("cron-plan", 0)
	if err != nil {
		t.Fatalf("PausePlan(cron-plan, 0): %v", err)
	}
	if _, ok := resumedState.PausedPlansUntilMs["cron-plan"]; ok {
		t.Fatalf("expected cron-plan removed from pause states on resume, got %v", resumedState.PausedPlansUntilMs)
	}
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected resumed cron pending run back at 11:00Z, got %v", got)
	}

	// Advance clock past interval pauses -> auto-expiry clears them and reschedules normally.
	setNow(baseTime.Add(3 * time.Hour)) // 13:15Z
	if !orch.PlanPausedUntil("interval-local").IsZero() {
		t.Fatalf("expected expired pause to return zero time")
	}
	if got := orch.RuntimeState().PausedPlansUntilMs; len(got) != 0 {
		t.Fatalf("expected all pauses expired and empty, got %v", got)
	}
	if err := orch.ScheduleDefaultTasks(makeCfg(false)); err != nil {
		t.Fatalf("ScheduleDefaultTasks after expiry: %v", err)
	}
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected cron run at 14:00Z after clock advance, got %v", got)
	}
}

func TestNewOrchestratorCronLastRunTimeWithoutPriorPruneOrCheck(t *testing.T) {
	t.Parallel()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cronSched := func() *v1.Schedule {
		return &v1.Schedule{
			Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
		}
	}
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:       "repo1",
				Guid:     guid,
				Uri:      t.TempDir(),
				Password: "test",
				PrunePolicy: &v1.PrunePolicy{
					Schedule:         cronSched(),
					MaxUnusedPercent: 10,
				},
				CheckPolicy: &v1.CheckPolicy{
					Schedule: cronSched(),
				},
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule: cronSched(),
					Retention: &v1.RetentionPolicy{
						Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
					},
				},
			},
		},
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	backupAt := time.Now().Add(-24 * time.Hour)
	if err := opLog.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          "repo1",
		RepoGuid:        guid,
		PlanId:          "plan1",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: backupAt.UnixMilli(),
		UnixTimeEndMs:   backupAt.Add(time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	before := time.Now()
	if _, err := NewOrchestratorWithEngines(nil, cfgMgr, opLog, ls); err != nil {
		t.Fatalf("NewOrchestratorWithEngines failed: %v", err)
	}
	after := time.Now()

	var pendingPrune, pendingCheck, pendingForget int
	if err := opLog.Query(oplog.Query{}.SetRepoGUID(guid), func(op *v1.Operation) error {
		if op.Status != v1.OperationStatus_STATUS_PENDING {
			return nil
		}
		if op.UnixTimeStartMs < before.Add(-time.Second).UnixMilli() || op.UnixTimeStartMs > after.Add(time.Second).UnixMilli() {
			t.Errorf("pending op %T has unexpected UnixTimeStartMs %d (expected around [%d, %d])",
				op.Op, op.UnixTimeStartMs, before.UnixMilli(), after.UnixMilli())
		}
		switch op.Op.(type) {
		case *v1.Operation_OperationPrune:
			pendingPrune++
		case *v1.Operation_OperationCheck:
			pendingCheck++
		case *v1.Operation_OperationForget:
			pendingForget++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if pendingPrune != 1 || pendingCheck != 1 || pendingForget != 1 {
		t.Fatalf("expected 1 pending prune/check/forget each, got prune=%d check=%d forget=%d",
			pendingPrune, pendingCheck, pendingForget)
	}
}

func TestConfigValidateAndOrchestratorBootContract(t *testing.T) {
	t.Parallel()

	timeBucketed := func() *v1.RetentionPolicy {
		return &v1.RetentionPolicy{
			Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
				PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
					Hourly:  24,
					Daily:   30,
					Monthly: 12,
				},
			},
		}
	}
	keepLastN := func(n int32) *v1.RetentionPolicy {
		return &v1.RetentionPolicy{
			Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: n},
		}
	}

	type configSpec struct {
		name              string
		wantPendingForget int
		build             func(guid, repoURI, backupPath string) *v1.Config
	}

	configSpecs := []configSpec{
		{
			name:              "webui_defaults",
			wantPendingForget: 0,
			build: func(guid, repoURI, backupPath string) *v1.Config {
				return &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "boot-contract",
					Auth:     &v1.Auth{Disabled: true},
					Repos: []*v1.Repo{
						{
							Id:       "repo1",
							Guid:     guid,
							Uri:      repoURI,
							Password: "test",
							PrunePolicy: &v1.PrunePolicy{
								MaxUnusedPercent: 10,
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							CheckPolicy: &v1.CheckPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							ForgetPolicy: &v1.ForgetPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Disabled{Disabled: true},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
								Retention: timeBucketed(),
							},
						},
					},
					Plans: []*v1.Plan{
						{
							Id:    "plan1",
							Repo:  "repo1",
							Paths: []string{backupPath},
							Schedule: &v1.Schedule{
								Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
								Clock:    v1.Schedule_CLOCK_LOCAL,
							},
							Retention: timeBucketed(),
						},
					},
				}
			},
		},
		{
			name:              "active_cron_forget",
			wantPendingForget: 1,
			build: func(guid, repoURI, backupPath string) *v1.Config {
				return &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "boot-contract",
					Auth:     &v1.Auth{Disabled: true},
					Repos: []*v1.Repo{
						{
							Id:       "repo1",
							Guid:     guid,
							Uri:      repoURI,
							Password: "test",
							PrunePolicy: &v1.PrunePolicy{
								MaxUnusedPercent: 10,
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							CheckPolicy: &v1.CheckPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							ForgetPolicy: &v1.ForgetPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
								Retention: keepLastN(5),
							},
						},
					},
					Plans: []*v1.Plan{
						{
							Id:    "plan1",
							Repo:  "repo1",
							Paths: []string{backupPath},
							Schedule: &v1.Schedule{
								Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
								Clock:    v1.Schedule_CLOCK_LOCAL,
							},
							Retention: timeBucketed(),
						},
					},
				}
			},
		},
		{
			name:              "interval_last_run_time",
			wantPendingForget: 1,
			build: func(guid, repoURI, backupPath string) *v1.Config {
				return &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "boot-contract",
					Auth:     &v1.Auth{Disabled: true},
					Repos: []*v1.Repo{
						{
							Id:       "repo1",
							Guid:     guid,
							Uri:      repoURI,
							Password: "test",
							PrunePolicy: &v1.PrunePolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 30},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							CheckPolicy: &v1.CheckPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 30},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							ForgetPolicy: &v1.ForgetPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 30},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
								Retention: keepLastN(5),
							},
						},
					},
					Plans: []*v1.Plan{
						{
							Id:    "plan1",
							Repo:  "repo1",
							Paths: []string{backupPath},
							Schedule: &v1.Schedule{
								Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 12},
								Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
							},
							Retention: keepLastN(5),
						},
					},
				}
			},
		},
		{
			name:              "extended_quartz_cron",
			wantPendingForget: 0,
			build: func(guid, repoURI, backupPath string) *v1.Config {
				return &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "boot-contract",
					Auth:     &v1.Auth{Disabled: true},
					Repos: []*v1.Repo{
						{
							Id:       "repo1",
							Guid:     guid,
							Uri:      repoURI,
							Password: "test",
							PrunePolicy: &v1.PrunePolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#1"},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
							CheckPolicy: &v1.CheckPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Cron{Cron: "0 0 L * *"},
									Clock:    v1.Schedule_CLOCK_UTC,
								},
							},
							ForgetPolicy: &v1.ForgetPolicy{
								Schedule: &v1.Schedule{
									Schedule: &v1.Schedule_Disabled{Disabled: true},
									Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
								},
							},
						},
					},
					Plans: []*v1.Plan{
						{
							Id:    "plan1",
							Repo:  "repo1",
							Paths: []string{backupPath},
							Schedule: &v1.Schedule{
								Schedule: &v1.Schedule_Cron{Cron: "0 0 15W * *"},
								Clock:    v1.Schedule_CLOCK_LOCAL,
							},
							Retention: keepLastN(5),
						},
					},
				}
			},
		},
	}

	now := time.Now()
	oplogStates := []struct {
		name string
		seed func(t *testing.T, opLog *oplog.OpLog, instance, guid string)
	}{
		{
			name: "empty",
			seed: func(t *testing.T, opLog *oplog.OpLog, instance, guid string) {},
		},
		{
			name: "post_first_backup",
			seed: func(t *testing.T, opLog *oplog.OpLog, instance, guid string) {
				t.Helper()
				start := now.Add(-24 * time.Hour)
				if err := opLog.Add(&v1.Operation{
					InstanceId:      instance,
					RepoId:          "repo1",
					RepoGuid:        guid,
					PlanId:          "plan1",
					Status:          v1.OperationStatus_STATUS_SUCCESS,
					UnixTimeStartMs: start.UnixMilli(),
					UnixTimeEndMs:   start.Add(time.Minute).UnixMilli(),
					Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "post_maintenance_and_backup",
			seed: func(t *testing.T, opLog *oplog.OpLog, instance, guid string) {
				t.Helper()
				maintAt := now.Add(-48 * time.Hour)
				backupAt := now.Add(-24 * time.Hour)
				for _, op := range []*v1.Operation{
					{
						InstanceId:      instance,
						RepoId:          "repo1",
						RepoGuid:        guid,
						PlanId:          tasks.PlanForSystemTasks,
						Status:          v1.OperationStatus_STATUS_SUCCESS,
						UnixTimeStartMs: maintAt.UnixMilli(),
						UnixTimeEndMs:   maintAt.Add(time.Minute).UnixMilli(),
						Op:              &v1.Operation_OperationPrune{OperationPrune: &v1.OperationPrune{}},
					},
					{
						InstanceId:      instance,
						RepoId:          "repo1",
						RepoGuid:        guid,
						PlanId:          tasks.PlanForSystemTasks,
						Status:          v1.OperationStatus_STATUS_SUCCESS,
						UnixTimeStartMs: maintAt.UnixMilli(),
						UnixTimeEndMs:   maintAt.Add(time.Minute).UnixMilli(),
						Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
					},
					{
						InstanceId:      instance,
						RepoId:          "repo1",
						RepoGuid:        guid,
						PlanId:          tasks.PlanForSystemTasks,
						Status:          v1.OperationStatus_STATUS_SUCCESS,
						UnixTimeStartMs: maintAt.UnixMilli(),
						UnixTimeEndMs:   maintAt.Add(time.Minute).UnixMilli(),
						Op:              &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}},
					},
					{
						InstanceId:      instance,
						RepoId:          "repo1",
						RepoGuid:        guid,
						PlanId:          "plan1",
						Status:          v1.OperationStatus_STATUS_SUCCESS,
						UnixTimeStartMs: backupAt.UnixMilli(),
						UnixTimeEndMs:   backupAt.Add(time.Minute).UnixMilli(),
						Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
					},
				} {
					if err := opLog.Add(op); err != nil {
						t.Fatal(err)
					}
				}
			},
		},
		{
			name: "incomplete_inprogress_backup",
			seed: func(t *testing.T, opLog *oplog.OpLog, instance, guid string) {
				t.Helper()
				if err := opLog.Add(&v1.Operation{
					InstanceId:      instance,
					RepoId:          "repo1",
					RepoGuid:        guid,
					PlanId:          "plan1",
					Status:          v1.OperationStatus_STATUS_INPROGRESS,
					UnixTimeStartMs: now.Add(-time.Hour).UnixMilli(),
					Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	assertPendingCounts := func(t *testing.T, opLog *oplog.OpLog, guid string, wantBackup, wantPrune, wantCheck, wantForget int) {
		t.Helper()
		var gotBackup, gotPrune, gotCheck, gotForget int
		if err := opLog.Query(oplog.Query{}.SetRepoGUID(guid), func(op *v1.Operation) error {
			if op.Status != v1.OperationStatus_STATUS_PENDING {
				return nil
			}
			if op.UnixTimeStartMs <= 0 || time.UnixMilli(op.UnixTimeStartMs).Year() < 2000 {
				t.Errorf("pending op %T has invalid UnixTimeStartMs %d", op.Op, op.UnixTimeStartMs)
			}
			switch op.Op.(type) {
			case *v1.Operation_OperationBackup:
				gotBackup++
			case *v1.Operation_OperationPrune:
				gotPrune++
			case *v1.Operation_OperationCheck:
				gotCheck++
			case *v1.Operation_OperationForget:
				gotForget++
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if gotBackup != wantBackup || gotPrune != wantPrune || gotCheck != wantCheck || gotForget != wantForget {
			t.Fatalf("pending ops = (backup:%d prune:%d check:%d forget:%d), want (%d, %d, %d, %d)",
				gotBackup, gotPrune, gotCheck, gotForget,
				wantBackup, wantPrune, wantCheck, wantForget)
		}
	}

	for _, cs := range configSpecs {
		for _, osState := range oplogStates {
			t.Run(cs.name+"/"+osState.name, func(t *testing.T) {
				t.Parallel()

				guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
				cfg := cs.build(guid, t.TempDir(), t.TempDir())
				if err := config.ValidateConfig(cfg); err != nil {
					t.Fatalf("ValidateConfig failed: %v", err)
				}

				opLog, err := oplog.NewOpLog(memstore.NewMemStore())
				if err != nil {
					t.Fatal(err)
				}
				osState.seed(t, opLog, cfg.Instance, guid)

				ls, err := logstore.NewLogStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ls.Close() })

				cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
				orch, err := NewOrchestratorWithEngines(nil, cfgMgr, opLog, ls)
				if err != nil {
					t.Fatalf("NewOrchestratorWithEngines failed: %v", err)
				}

				assertPendingCounts(t, opLog, guid, 1, 1, 1, cs.wantPendingForget)

				// Live config reload adding a second plan must also succeed without dropping repo tasks.
				updated := proto.Clone(cfg).(*v1.Config)
				plan2 := proto.Clone(updated.Plans[0]).(*v1.Plan)
				plan2.Id = "plan2"
				plan2.Paths = []string{t.TempDir()}
				updated.Plans = append(updated.Plans, plan2)
				if err := config.ValidateConfig(updated); err != nil {
					t.Fatalf("ValidateConfig(updated) failed: %v", err)
				}
				if err := orch.applyConfig(updated); err != nil {
					t.Fatalf("applyConfig(updated) failed: %v", err)
				}

				assertPendingCounts(t, opLog, guid, 2, 1, 1, cs.wantPendingForget)
			})
		}
	}
}

func TestReadOnlyTaskRunner(t *testing.T) {
	t.Parallel()

	// InstanceID must not panic when config is nil.
	nilCfgRunner := &taskRunnerImpl{}
	if got := nilCfgRunner.InstanceID(); got != "" {
		t.Fatalf("taskRunnerImpl(nil config).InstanceID() = %q, want empty", got)
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	var hookHits atomic.Int32
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "ro-instance",
		Repos: []*v1.Repo{
			{
				Id:       "repo1",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_SUCCESS},
						Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: hookSrv.URL}},
					},
				},
			},
		},
	}
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestratorWithEngines(nil, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines: %v", err)
	}

	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskName: "test", TaskType: "test", TaskRepo: cfg.Repos[0]},
		Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}
	runner := NewReadOnlyTaskRunner(orch, task)

	if got := runner.InstanceID(); got != "ro-instance" {
		t.Fatalf("InstanceID() = %q, want ro-instance", got)
	}
	if err := runner.CreateOperation(&v1.Operation{RepoId: "repo1"}); err != nil {
		t.Fatalf("CreateOperation: %v", err)
	}
	if err := runner.UpdateOperation(&v1.Operation{Id: 1, RepoId: "repo1"}); err != nil {
		t.Fatalf("UpdateOperation: %v", err)
	}
	if err := runner.DeleteOperation(1); err != nil {
		t.Fatalf("DeleteOperation: %v", err)
	}
	if err := runner.ScheduleTask(task, tasks.TaskPriorityDefault); err != nil {
		t.Fatalf("ScheduleTask: %v", err)
	}
	if err := runner.ExecuteHooks(context.Background(), []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_SUCCESS}, tasks.HookVars{}); err != nil {
		t.Fatalf("ExecuteHooks: %v", err)
	}
	if got := hookHits.Load(); got != 0 {
		t.Fatalf("ExecuteHooks triggered %d HTTP requests, want 0", got)
	}
	if ro, err := runner.GetRepoOrchestrator("repo1"); err == nil || ro != nil {
		t.Fatalf("GetRepoOrchestrator = (%v, %v), want (nil, non-nil error)", ro, err)
	}
	logID, w, err := runner.LogrefWriter()
	if err != nil || logID != "" || w == nil {
		t.Fatalf("LogrefWriter = (%q, %v, %v), want (\"\", non-nil writer, nil)", logID, w, err)
	}
	if _, err := w.Write([]byte("discarded")); err != nil {
		t.Fatalf("LogrefWriter.Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("LogrefWriter.Close: %v", err)
	}

	var opCount int
	if err := opLog.Query(oplog.Query{}, func(*v1.Operation) error {
		opCount++
		return nil
	}); err != nil {
		t.Fatalf("opLog.Query: %v", err)
	}
	if opCount != 0 {
		t.Fatalf("opLog entries = %d, want 0", opCount)
	}
	var logCount int
	if err := ls.SelectAll(func(string, int64) {
		logCount++
	}); err != nil {
		t.Fatalf("logStore.SelectAll: %v", err)
	}
	if logCount != 0 {
		t.Fatalf("logStore entries = %d, want 0", logCount)
	}
}

func copyDirForTest(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

func TestAutoInitializeRecordsOperationAndBackfillsGuid(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	flags := []string{"--no-cache", "--insecure-no-password"}
	t.Run("success records OperationInitialize with guid and output logref", func(t *testing.T) {
		t.Parallel()

		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "test-instance",
					Repos: []*v1.Repo{
						{Id: "repo-ok", Uri: t.TempDir(), Flags: flags, AutoInitialize: true},
					},
				},
			},
		}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		ls, err := logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ls.Close() })

		orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, ls)
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}
		wantGUID := config.FindRepo(orch.Config(), "repo-ok").GetGuid()
		if wantGUID == "" {
			t.Fatal("expected initialized repo guid")
		}

		var initOps []*v1.Operation
		if err := opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationInitialize() != nil {
				initOps = append(initOps, op)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(initOps) != 1 {
			t.Fatalf("expected 1 OperationInitialize, got %d", len(initOps))
		}
		op := initOps[0]
		if op.Status != v1.OperationStatus_STATUS_SUCCESS {
			t.Fatalf("expected STATUS_SUCCESS, got %v (msg=%q)", op.Status, op.DisplayMessage)
		}
		if op.RepoGuid != wantGUID {
			t.Fatalf("expected RepoGuid %q, got %q", wantGUID, op.RepoGuid)
		}
		logref := op.GetOperationInitialize().GetOutputLogref()
		if logref == "" {
			t.Fatal("expected OutputLogref to be populated")
		}
		rc, err := ls.Open(logref)
		if err != nil {
			t.Fatalf("ls.Open(%q): %v", logref, err)
		}
		defer rc.Close()
		out, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("io.ReadAll: %v", err)
		}
		if len(out) == 0 {
			t.Fatal("expected initialize output log to be non-empty")
		}
	})

	t.Run("failure records empty guid and subsequent reconcile backfills it", func(t *testing.T) {
		t.Parallel()

		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "test-instance",
					Repos: []*v1.Repo{
						{Id: "repo-recover", Uri: "nosuchbackend:repo", Flags: flags, AutoInitialize: true},
					},
				},
			},
		}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		ls, err := logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ls.Close() })

		orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, ls)
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}

		// Record a failed auto-init attempt directly (since nosuchbackend:repo fails probe before init).
		if _, err := orch.InitializeRepo(context.Background(), &v1.Repo{
			Id:             "repo-recover",
			Uri:            filepath.Join(t.TempDir(), "missing-parent", "child"),
			Flags:          []string{`--broken "unclosed`},
			AutoInitialize: true,
		}); err == nil {
			t.Fatal("expected failed InitializeRepo")
		}

		var failedID int64
		if err := opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationInitialize() != nil {
				failedID = op.Id
				if op.Status != v1.OperationStatus_STATUS_ERROR {
					t.Fatalf("expected STATUS_ERROR, got %v", op.Status)
				}
				if op.RepoGuid != "" {
					t.Fatalf("expected empty RepoGuid on failed init, got %q", op.RepoGuid)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if failedID == 0 {
			t.Fatal("expected failed OperationInitialize in oplog")
		}

		reachableDir := t.TempDir()
		if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			c.Repos[0].Uri = reachableDir
			c.Modno++
			return c, nil
		}); err != nil {
			t.Fatal(err)
		}

		hasPending, newlyActive, err := orch.reconcilePendingRepos(context.Background())
		if err != nil {
			t.Fatalf("reconcilePendingRepos: %v", err)
		}
		if hasPending || len(newlyActive) != 1 {
			t.Fatalf("expected resolved repo, got hasPending=%v newlyActive=%d", hasPending, len(newlyActive))
		}
		wantGUID := newlyActive[0].Guid
		if wantGUID == "" {
			t.Fatal("expected newlyActive repo guid")
		}

		// RefreshConfig applies the committed config and backfills empty-GUID init ops.
		if err := orch.RefreshConfig(); err != nil {
			t.Fatalf("RefreshConfig: %v", err)
		}

		backfilled, err := opLog.Get(failedID)
		if err != nil {
			t.Fatalf("opLog.Get(failedID): %v", err)
		}
		if backfilled.RepoGuid != wantGUID {
			t.Fatalf("expected failed init op RepoGuid backfilled to %q, got %q", wantGUID, backfilled.RepoGuid)
		}
	})

	t.Run("startup scan backfills pre-existing empty-guid failed init op", func(t *testing.T) {
		t.Parallel()

		cfgMgr := &config.ConfigManager{
			Store: &config.MemoryStore{
				Config: &v1.Config{
					Version:  migrations.CurrentVersion,
					Instance: "test-instance",
					Repos: []*v1.Repo{
						{Id: "repo-restart", Uri: t.TempDir(), Flags: flags, AutoInitialize: true},
					},
				},
			},
		}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		priorFailed := &v1.Operation{
			InstanceId:      "test-instance",
			RepoId:          "repo-restart",
			RepoGuid:        "",
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_ERROR,
			UnixTimeStartMs: time.Now().Add(-time.Minute).UnixMilli(),
			UnixTimeEndMs:   time.Now().Add(-time.Minute).UnixMilli(),
			Op:              &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}},
		}
		if err := opLog.Add(priorFailed); err != nil {
			t.Fatalf("opLog.Add(priorFailed): %v", err)
		}
		ls, err := logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ls.Close() })

		orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, ls)
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}
		wantGUID := config.FindRepo(orch.Config(), "repo-restart").GetGuid()
		if wantGUID == "" {
			t.Fatal("expected initialized repo guid")
		}

		backfilled, err := opLog.Get(priorFailed.Id)
		if err != nil {
			t.Fatalf("opLog.Get(priorFailed): %v", err)
		}
		if backfilled.RepoGuid != wantGUID {
			t.Fatalf("expected pre-existing failed init op RepoGuid backfilled to %q, got %q", wantGUID, backfilled.RepoGuid)
		}
	})
}
