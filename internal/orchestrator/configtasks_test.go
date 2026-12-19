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

	gcTask := tasks.NewCollectGarbageTask(nil)
	specs, err := buildConfigTasks(cfg, gcTask)
	if err != nil {
		t.Fatalf("buildConfigTasks: %v", err)
	}

	got := make(map[managedTaskKey]int, len(specs))
	for _, sp := range specs {
		if _, dup := got[sp.Key]; dup {
			t.Fatalf("duplicate managed task key %s", sp.Key)
		}
		if sp.Key == managedKeyCollectGarbage() && sp.Task != gcTask {
			t.Fatal("expected buildConfigTasks to reuse passed gcTask instance")
		}
		got[sp.Key] = sp.Priority
	}

	want := map[managedTaskKey]int{
		managedKeyCollectGarbage():        tasks.TaskPriorityDefault,
		managedKeyBackup("plan1"):         tasks.TaskPriorityDefault,
		managedKeyPrune("repo1"):          tasks.TaskPriorityPrune,
		managedKeyCheck("repo1"):          tasks.TaskPriorityCheck,
		managedKeyScheduledForget("repo1"): tasks.TaskPriorityForget,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d specs (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for k, wantPrio := range want {
		if gotPrio, ok := got[k]; !ok || gotPrio != wantPrio {
			t.Fatalf("key %s: got (%d, %v), want (%d, true)", k, gotPrio, ok, wantPrio)
		}
	}

	// Verify key formatting.
	if gotStr := managedKeyCollectGarbage().String(); gotStr != tasks.TaskTypeCollectGarbage {
		t.Fatalf("gc key String() = %q, want %q", gotStr, tasks.TaskTypeCollectGarbage)
	}
	if gotStr := managedKeyBackup("plan1").String(); gotStr != "backup:plan1" {
		t.Fatalf("backup key String() = %q, want %q", gotStr, "backup:plan1")
	}
	if gotStr := managedKeyPrune("repo1").String(); gotStr != "prune:repo1" {
		t.Fatalf("prune key String() = %q, want %q", gotStr, "prune:repo1")
	}

	// Missing repo for plan fails cleanly.
	badCfg := &v1.Config{
		Instance: "inst1",
		Plans:    []*v1.Plan{{Id: "orphan", Repo: "missing"}},
	}
	if _, err := buildConfigTasks(badCfg, nil); err == nil {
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

	if err := validateTaskForConfig(nil, cfg); err == nil {
		t.Fatal("expected error for nil task")
	}
	if err := validateTaskForConfig(tasks.NewCollectGarbageTask(nil), nil); err == nil {
		t.Fatal("expected error for nil config")
	}
	if err := validateTaskForConfig(tasks.NewCollectGarbageTask(nil), cfg); err != nil {
		t.Fatalf("unexpected error for global task: %v", err)
	}
	if err := validateTaskForConfig(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), cfg); err != nil {
		t.Fatalf("unexpected error for valid backup task: %v", err)
	}
	if err := validateTaskForConfig(tasks.NewPruneTask(repo1, tasks.PlanForSystemTasks, true), cfg); err != nil {
		t.Fatalf("unexpected error for system plan task: %v", err)
	}

	// Missing repo
	missingRepoTask := tasks.NewCheckTask(&v1.Repo{Id: "gone", Guid: "guid-x"}, tasks.PlanForSystemTasks, true)
	if err := validateTaskForConfig(missingRepoTask, cfg); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("expected ErrRepoNotFound, got %v", err)
	}

	// GUID mismatch
	changedGUIDTask := tasks.NewCheckTask(&v1.Repo{Id: "repo1", Guid: "other-guid"}, tasks.PlanForSystemTasks, true)
	if err := validateTaskForConfig(changedGUIDTask, cfg); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("expected ErrRepoNotFound on guid mismatch, got %v", err)
	}

	// Missing plan
	missingPlanTask := tasks.NewOneoffBackupTask(repo1, &v1.Plan{Id: "deleted-plan", Repo: "repo1"}, time.Now(), false)
	if err := validateTaskForConfig(missingPlanTask, cfg); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound, got %v", err)
	}

	// Plan moved to another repo
	movedPlanCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{{Id: "plan1", Repo: "repo2"}},
	}
	if err := validateTaskForConfig(tasks.NewOneoffBackupTask(repo1, plan1, time.Now(), false), movedPlanCfg); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound when plan repo changed, got %v", err)
	}

	// PlanOptional tasks survive deleted plans while repo stays valid.
	cfgNoPlan := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}
	planOptionalTasks := []tasks.Task{
		tasks.NewOneoffRestoreTask(repo1, "plan1", 0, time.Now(), "snap1", "/", "/tmp/out"),
		tasks.NewOneoffForgetSnapshotTask(repo1, "plan1", 0, time.Now(), "snap1"),
		tasks.NewOneoffRunCommandTask(repo1, "plan1", 0, time.Now(), "snapshots"),
		tasks.NewPruneTask(repo1, "plan1", true),
		tasks.NewCheckTask(repo1, "plan1", true),
		tasks.NewScheduledForgetTask(repo1, "plan1", true),
		tasks.NewStatsTask(repo1, "plan1", true),
	}
	for _, task := range planOptionalTasks {
		if err := validateTaskForConfig(task, cfgNoPlan); err != nil {
			t.Fatalf("expected %s to survive plan removal, got %v", task.Name(), err)
		}
	}
}
