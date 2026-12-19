package orchestrator

import (
	"errors"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func TestBuildConfigTasks(t *testing.T) {
	t.Parallel()

	repo1 := &v1.Repo{Id: "repo1", Guid: "guid-1"}
	remoteRepo := &v1.Repo{Id: "remote", Guid: "guid-r", OriginInstanceId: "peer-1"}
	plan1 := &v1.Plan{Id: "plan1", Repo: "repo1"}
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, remoteRepo},
		Plans:    []*v1.Plan{plan1},
	}

	specs, err := BuildConfigTasks(cfg, nil)
	if err != nil {
		t.Fatalf("BuildConfigTasks: %v", err)
	}

	got := make(map[ManagedTaskKey]int, len(specs))
	for _, sp := range specs {
		if _, dup := got[sp.Key]; dup {
			t.Fatalf("duplicate managed task key %s", sp.Key)
		}
		got[sp.Key] = sp.Priority
	}

	want := map[ManagedTaskKey]int{
		ManagedKeyCollectGarbage():        tasks.TaskPriorityDefault,
		ManagedKeyBackup("plan1"):         tasks.TaskPriorityDefault,
		ManagedKeyPrune("repo1"):          tasks.TaskPriorityPrune,
		ManagedKeyCheck("repo1"):          tasks.TaskPriorityCheck,
		ManagedKeyScheduledForget("repo1"): tasks.TaskPriorityForget,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d specs (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for k, wantPrio := range want {
		if gotPrio, ok := got[k]; !ok || gotPrio != wantPrio {
			t.Fatalf("key %s: got (%d, %v), want (%d, true)", k, gotPrio, ok, wantPrio)
		}
	}

	// Missing repo for plan fails cleanly.
	badCfg := &v1.Config{
		Instance: "inst1",
		Plans:    []*v1.Plan{{Id: "orphan", Repo: "missing"}},
	}
	if _, err := BuildConfigTasks(badCfg, nil); err == nil {
		t.Fatal("expected error when plan references missing repo")
	}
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

	// PlanOptional tasks (restore and forget_snapshot) survive deleted plans while repo stays valid.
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
