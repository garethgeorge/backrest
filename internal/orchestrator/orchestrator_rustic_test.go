package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	"github.com/garethgeorge/backrest/internal/rusticinstaller"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/garethgeorge/backrest/test/helpers"
)

func TestOrchestrator_MixedResticAndRustic(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("find restic binary: %v", err)
	}
	rusticBin := helpers.RusticBinary(t)

	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "data.txt"), []byte("orchestrator test\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "mixed-inst",
		Repos: []*v1.Repo{
			{
				Id:             "restic-repo",
				Engine:         v1.Repo_ENGINE_RESTIC,
				Uri:            filepath.Join(tmp, "restic-repo"),
				Password:       "pw1",
				Flags:          []string{"--no-cache"},
				AutoInitialize: true,
			},
			{
				Id:             "rustic-repo",
				Engine:         v1.Repo_ENGINE_RUSTIC,
				Uri:            filepath.Join(tmp, "rustic-repo"),
				Password:       "pw2",
				Flags:          []string{"--no-cache"},
				AutoInitialize: true,
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "rustic-plan",
				Repo:  "rustic-repo",
				Paths: []string{srcDir},
			},
		},
	}

	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	engines := repo.NewEngineRegistry().
		Register(repo.EngineRestic, repo.EngineConfig{
			BinPath:      resticBin,
			VersionProbe: resticinstaller.GetResticVersion,
		}).
		Register(repo.EngineRustic, repo.EngineConfig{
			BinPath:      rusticBin,
			VersionProbe: rusticinstaller.GetRusticVersion,
		})
	orch, err := NewOrchestratorWithEngines(engines, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines() error = %v", err)
	}

	caps := orch.Capabilities()
	if len(caps.Engines) != 2 {
		t.Fatalf("expected 2 engines in Capabilities, got %+v", caps.Engines)
	}
	for _, ei := range caps.Engines {
		if !ei.Available || ei.Version == "" {
			t.Fatalf("expected engine %v available with version, got %+v", ei.Engine, ei)
		}
	}

	initCtx, initCancel := context.WithTimeout(context.Background(), 60*time.Second)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		orch.Run(initCtx)
	}()
	t.Cleanup(func() {
		initCancel()
		wg.Wait()
	})

	var updatedCfg *v1.Config
	testutil.Try(t, initCtx, func() error {
		c, err := cfgMgr.Get()
		if err != nil {
			return err
		}
		for _, r := range c.Repos {
			if r.Guid == "" {
				return fmt.Errorf("repo %q guid not persisted yet", r.Id)
			}
			if config.FindRepo(orch.Config(), r.Id) == nil {
				return fmt.Errorf("repo %q not active in orchestrator yet", r.Id)
			}
		}
		updatedCfg = c
		return nil
	})
	initCancel()
	wg.Wait()

	for _, r := range updatedCfg.Repos {
		if r.Guid == "" || !r.AutoInitialize {
			t.Fatalf("expected repo %q initialized with guid and AutoInitialize=true preserved, got %+v", r.Id, r)
		}
	}

	rusticRepo := config.FindRepo(updatedCfg, "rustic-repo")
	rusticPlan := config.FindPlan(updatedCfg, "rustic-plan")
	ctx := context.Background()

	// Run a one-off backup task and a stats task through Orchestrator.RunTask.
	st, err := orch.CreateUnscheduledTask(
		tasks.NewOneoffBackupTask(rusticRepo, rusticPlan, time.Now(), false),
		tasks.TaskPriorityInteractive,
		time.Now(),
	)
	if err != nil {
		t.Fatalf("CreateUnscheduledTask(backup) error = %v", err)
	}
	if err := orch.RunTask(ctx, st); err != nil {
		t.Fatalf("RunTask(backup) error = %v", err)
	}

	statsTask, err := orch.CreateUnscheduledTask(
		tasks.NewStatsTask(rusticRepo, tasks.PlanForSystemTasks, true),
		tasks.TaskPriorityInteractive,
		time.Now(),
	)
	if err != nil {
		t.Fatalf("CreateUnscheduledTask(stats) error = %v", err)
	}
	if err := orch.RunTask(ctx, statsTask); err != nil {
		t.Fatalf("RunTask(stats) error = %v", err)
	}
}

func TestOrchestrator_RusticDisabledReturnsClearError(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("find restic binary: %v", err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "disabled-inst",
		Repos: []*v1.Repo{
			{
				Id:       "rustic-repo",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Engine:   v1.Repo_ENGINE_RUSTIC,
				Uri:      t.TempDir(),
				Password: "pw",
			},
		},
	}

	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{
		BinPath:      resticBin,
		VersionProbe: resticinstaller.GetResticVersion,
	})
	orch, err := NewOrchestratorWithEngines(engines, cfgMgr, nil, nil)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines() error = %v", err)
	}

	caps := orch.Capabilities()
	var sawRustic bool
	for _, ei := range caps.Engines {
		if ei.Engine == v1.Repo_ENGINE_RUSTIC {
			sawRustic = true
			if ei.Available {
				t.Fatalf("expected rustic capability Available=false when rusticBin empty")
			}
		}
	}
	if !sawRustic {
		t.Fatalf("expected ENGINE_RUSTIC entry in Capabilities()")
	}

	_, err = orch.GetRepoOrchestrator("rustic-repo")
	if err == nil || !strings.Contains(err.Error(), "--enable-rustic") {
		t.Fatalf("expected clear --enable-rustic error, got %v", err)
	}
}
