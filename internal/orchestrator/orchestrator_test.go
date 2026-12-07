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
			if c.Task.Type() == "backup" && c.Task.PlanID() == planID {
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
			if c.Task.Type() == "backup" && c.Task.PlanID() == "plan-pending" {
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
