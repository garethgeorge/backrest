package orchestrator

import (
	"errors"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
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

	specs, err := buildConfigTasks(cfg, nil)
	if err != nil {
		t.Fatalf("buildConfigTasks: %v", err)
	}

	byKey := make(map[managedTaskKey]managedTaskSpec, len(specs))
	for _, sp := range specs {
		if _, dup := byKey[sp.Key]; dup {
			t.Fatalf("duplicate managed task key %+v", sp.Key)
		}
		byKey[sp.Key] = sp
	}

	gcKey := managedTaskKey{taskType: tasks.TaskTypeCollectGarbage}
	planKey := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}
	pruneKey := managedTaskKey{taskType: tasks.TaskTypePrune, targetID: "repo1"}
	checkKey := managedTaskKey{taskType: tasks.TaskTypeCheck, targetID: "repo1"}
	forgetKey := managedTaskKey{taskType: tasks.TaskTypeScheduledForget, targetID: "repo1"}

	want := map[managedTaskKey]int{
		gcKey:     tasks.TaskPriorityDefault,
		planKey:   tasks.TaskPriorityDefault,
		pruneKey:  tasks.TaskPriorityPrune,
		checkKey:  tasks.TaskPriorityCheck,
		forgetKey: tasks.TaskPriorityForget,
	}
	if len(byKey) != len(want) {
		t.Fatalf("got %d specs (%v), want %d", len(byKey), byKey, len(want))
	}
	for k, wantPrio := range want {
		if sp, ok := byKey[k]; !ok || sp.Priority != wantPrio {
			t.Fatalf("key %+v: got (%+v, %v), want prio %d", k, sp, ok, wantPrio)
		}
	}

	// Verify sameConfig semantics across unchanged, modified plan, and instance changes.
	cfg2 := proto.Clone(cfg).(*v1.Config)
	cfg2.Modno++
	cfg2.Plans[0].Paths = []string{"/changed"}
	specs2, err := buildConfigTasks(cfg2, nil)
	if err != nil {
		t.Fatalf("buildConfigTasks(cfg2): %v", err)
	}
	byKey2 := make(map[managedTaskKey]managedTaskSpec, len(specs2))
	for _, sp := range specs2 {
		byKey2[sp.Key] = sp
	}
	if byKey[planKey].sameConfig(byKey2[planKey]) {
		t.Fatal("expected modified plan1 sameConfig == false")
	}
	if !byKey[gcKey].sameConfig(byKey2[gcKey]) {
		t.Fatal("expected GC sameConfig == true")
	}
	if !byKey[pruneKey].sameConfig(byKey2[pruneKey]) {
		t.Fatal("expected unchanged repo1 prune sameConfig == true")
	}

	cfg3 := proto.Clone(cfg).(*v1.Config)
	cfg3.Instance = "inst2"
	specs3, err := buildConfigTasks(cfg3, nil)
	if err != nil {
		t.Fatalf("buildConfigTasks(cfg3): %v", err)
	}
	byKey3 := make(map[managedTaskKey]managedTaskSpec, len(specs3))
	for _, sp := range specs3 {
		byKey3[sp.Key] = sp
	}
	if !byKey[gcKey].sameConfig(byKey3[gcKey]) {
		t.Fatal("expected GC sameConfig == true across Instance change")
	}
	if byKey[planKey].sameConfig(byKey3[planKey]) || byKey[pruneKey].sameConfig(byKey3[pruneKey]) {
		t.Fatal("expected plan/repo sameConfig == false when Instance changes")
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
