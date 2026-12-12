package orchestrator

import (
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func TestBuildConfigTasks(t *testing.T) {
	t.Parallel()

	t.Run("nil config returns nil", func(t *testing.T) {
		specs, err := BuildConfigTasks(nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(specs) != 0 {
			t.Fatalf("expected 0 specs, got %d", len(specs))
		}
	})

	t.Run("missing repo for plan returns error", func(t *testing.T) {
		cfg := &v1.Config{
			Instance: "inst1",
			Plans: []*v1.Plan{
				{Id: "plan1", Repo: "missing-repo"},
			},
		}
		_, err := BuildConfigTasks(cfg, nil)
		if err == nil || !strings.Contains(err.Error(), "missing-repo") {
			t.Fatalf("expected missing repo error, got %v", err)
		}
	})

	t.Run("builds gc, plan backups, and local-only repo maintenance tasks", func(t *testing.T) {
		localRepo := &v1.Repo{Id: "local", Guid: "guid-local"}
		remoteRepo := &v1.Repo{Id: "remote", Guid: "guid-remote", OriginInstanceId: "peer-1"}
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{localRepo, remoteRepo},
			Plans: []*v1.Plan{
				{Id: "plan-local", Repo: "local"},
				{Id: "plan-remote", Repo: "remote"},
			},
		}

		specs, err := BuildConfigTasks(cfg, nil)
		if err != nil {
			t.Fatalf("BuildConfigTasks: %v", err)
		}

		got := make(map[ManagedTaskKey]ManagedTaskSpec, len(specs))
		for _, s := range specs {
			if _, dup := got[s.Key]; dup {
				t.Fatalf("duplicate managed task key %q", s.Key)
			}
			got[s.Key] = s
		}

		wantKeys := map[ManagedTaskKey]int{
			ManagedKeyCollectGarbage():        tasks.TaskPriorityDefault,
			ManagedKeyBackup("plan-local"):    tasks.TaskPriorityDefault,
			ManagedKeyBackup("plan-remote"):   tasks.TaskPriorityDefault,
			ManagedKeyPrune("local"):          tasks.TaskPriorityPrune,
			ManagedKeyCheck("local"):          tasks.TaskPriorityCheck,
			ManagedKeyScheduledForget("local"): tasks.TaskPriorityForget,
		}
		if len(got) != len(wantKeys) {
			t.Fatalf("expected %d tasks, got %d: %v", len(wantKeys), len(got), got)
		}
		for key, wantPrio := range wantKeys {
			spec, ok := got[key]
			if !ok {
				t.Fatalf("missing expected managed task key %q", key)
			}
			if spec.Priority != wantPrio {
				t.Fatalf("key %q priority = %d, want %d", key, spec.Priority, wantPrio)
			}
		}

		for _, forbidden := range []ManagedTaskKey{
			ManagedKeyPrune("remote"),
			ManagedKeyCheck("remote"),
			ManagedKeyScheduledForget("remote"),
		} {
			if _, ok := got[forbidden]; ok {
				t.Fatalf("unexpected remote repo maintenance task %q", forbidden)
			}
		}
	})
}

func TestValidateTaskForConfig(t *testing.T) {
	t.Parallel()

	repo1 := &v1.Repo{Id: "repo1", Guid: "guid-1"}
	repo2 := &v1.Repo{Id: "repo2", Guid: "guid-2"}
	plan1 := &v1.Plan{Id: "plan1", Repo: "repo1"}
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{plan1},
	}

	if err := ValidateTaskForConfig(nil, cfg); err == nil {
		t.Fatal("expected error for nil task")
	}
	if err := ValidateTaskForConfig(tasks.NewCollectGarbageTask(nil), nil); err == nil {
		t.Fatal("expected error for nil config")
	}
	if err := ValidateTaskForConfig(tasks.NewCollectGarbageTask(nil), cfg); err != nil {
		t.Fatalf("unexpected error for global task: %v", err)
	}
	if err := ValidateTaskForConfig(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), cfg); err != nil {
		t.Fatalf("unexpected error for valid backup task: %v", err)
	}
	if err := ValidateTaskForConfig(tasks.NewPruneTask(repo1, tasks.PlanForSystemTasks, true), cfg); err != nil {
		t.Fatalf("unexpected error for system plan task: %v", err)
	}

	// Missing repo
	missingRepoTask := tasks.NewCheckTask(&v1.Repo{Id: "gone", Guid: "guid-x"}, tasks.PlanForSystemTasks, true)
	if err := ValidateTaskForConfig(missingRepoTask, cfg); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("expected ErrRepoNotFound, got %v", err)
	}

	// GUID mismatch
	changedGUIDTask := tasks.NewCheckTask(&v1.Repo{Id: "repo1", Guid: "other-guid"}, tasks.PlanForSystemTasks, true)
	if err := ValidateTaskForConfig(changedGUIDTask, cfg); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("expected ErrRepoNotFound on guid mismatch, got %v", err)
	}

	// Missing plan
	missingPlanTask := tasks.NewOneoffBackupTask(repo1, &v1.Plan{Id: "deleted-plan", Repo: "repo1"}, time.Now(), false)
	if err := ValidateTaskForConfig(missingPlanTask, cfg); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound, got %v", err)
	}

	// Plan moved to another repo
	movedPlanCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{{Id: "plan1", Repo: "repo2"}},
	}
	if err := ValidateTaskForConfig(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), movedPlanCfg); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound when plan repo changed, got %v", err)
	}

	// restore and forget_snapshot survive deleted plans while repo stays valid
	cfgNoPlan := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}
	restoreTask := tasks.NewOneoffRestoreTask(repo1, "plan1", 0, time.Now(), "snap1", "/", "/tmp/out")
	if err := ValidateTaskForConfig(restoreTask, cfgNoPlan); err != nil {
		t.Fatalf("expected restore to survive plan removal, got %v", err)
	}
	forgetSnapTask := tasks.NewOneoffForgetSnapshotTask(repo1, "plan1", 0, time.Now(), "snap1")
	if err := ValidateTaskForConfig(forgetSnapTask, cfgNoPlan); err != nil {
		t.Fatalf("expected forget_snapshot to survive plan removal, got %v", err)
	}
}
