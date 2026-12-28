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

	gcKey := managedTaskKey{taskType: tasks.TaskTypeCollectGarbage}
	planKey := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}
	pruneKey := managedTaskKey{taskType: tasks.TaskTypePrune, targetID: "repo1"}
	checkKey := managedTaskKey{taskType: tasks.TaskTypeCheck, targetID: "repo1"}
	forgetKey := managedTaskKey{taskType: tasks.TaskTypeScheduledForget, targetID: "repo1"}

	cases := []struct {
		name      string
		cfg       *v1.Config
		wantOrder []managedTaskKey
		wantPrios map[managedTaskKey]int
		wantErr   bool
	}{
		{
			name: "nil config returns nil",
			cfg:  nil,
		},
		{
			name: "local repo and plan scheduled in deterministic order, remote repo skipped",
			cfg: &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{repo1, remoteRepo},
				Plans:    []*v1.Plan{plan1},
			},
			wantOrder: []managedTaskKey{gcKey, planKey, pruneKey, checkKey, forgetKey},
			wantPrios: map[managedTaskKey]int{
				gcKey:     tasks.TaskPriorityDefault,
				planKey:   tasks.TaskPriorityDefault,
				pruneKey:  tasks.TaskPriorityPrune,
				checkKey:  tasks.TaskPriorityCheck,
				forgetKey: tasks.TaskPriorityForget,
			},
		},
		{
			name: "plan referencing missing repo fails",
			cfg: &v1.Config{
				Instance: "inst1",
				Plans:    []*v1.Plan{{Id: "orphan", Repo: "missing"}},
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			specs, err := buildConfigTasks(tc.cfg, nil)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("buildConfigTasks: %v", err)
			}
			if len(specs) != len(tc.wantOrder) {
				t.Fatalf("got %d specs, want %d", len(specs), len(tc.wantOrder))
			}
			for i, wantKey := range tc.wantOrder {
				if specs[i].Key != wantKey {
					t.Fatalf("spec[%d].Key = %+v, want %+v", i, specs[i].Key, wantKey)
				}
				if specs[i].Priority != tc.wantPrios[wantKey] {
					t.Fatalf("spec[%d].Priority = %d, want %d", i, specs[i].Priority, tc.wantPrios[wantKey])
				}
			}
		})
	}
}

func TestManagedTaskSpecSameConfig(t *testing.T) {
	t.Parallel()

	baseCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{{Id: "repo1", Guid: "guid-1", Uri: "/tmp/r1"}},
		Plans:    []*v1.Plan{{Id: "plan1", Repo: "repo1", Paths: []string{"/data"}}},
	}
	specMap := func(t *testing.T, cfg *v1.Config) map[managedTaskKey]managedTaskSpec {
		t.Helper()
		specs, err := buildConfigTasks(cfg, nil)
		if err != nil {
			t.Fatalf("buildConfigTasks: %v", err)
		}
		m := make(map[managedTaskKey]managedTaskSpec, len(specs))
		for _, sp := range specs {
			m[sp.Key] = sp
		}
		return m
	}

	gcKey := managedTaskKey{taskType: tasks.TaskTypeCollectGarbage}
	planKey := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}
	pruneKey := managedTaskKey{taskType: tasks.TaskTypePrune, targetID: "repo1"}

	base := specMap(t, baseCfg)

	cases := []struct {
		name   string
		mutate func(*v1.Config)
		key    managedTaskKey
		want   bool
	}{
		{
			name:   "modno bump keeps plan unchanged",
			mutate: func(c *v1.Config) { c.Modno++ },
			key:    planKey,
			want:   true,
		},
		{
			name:   "modified plan paths invalidates plan",
			mutate: func(c *v1.Config) { c.Plans[0].Paths = []string{"/changed"} },
			key:    planKey,
			want:   false,
		},
		{
			name:   "modified plan paths keeps repo prune unchanged",
			mutate: func(c *v1.Config) { c.Plans[0].Paths = []string{"/changed"} },
			key:    pruneKey,
			want:   true,
		},
		{
			name:   "modified repo uri invalidates plan",
			mutate: func(c *v1.Config) { c.Repos[0].Uri = "/tmp/r2" },
			key:    planKey,
			want:   false,
		},
		{
			name:   "modified repo uri invalidates repo prune",
			mutate: func(c *v1.Config) { c.Repos[0].Uri = "/tmp/r2" },
			key:    pruneKey,
			want:   false,
		},
		{
			name:   "instance change invalidates plan",
			mutate: func(c *v1.Config) { c.Instance = "inst2" },
			key:    planKey,
			want:   false,
		},
		{
			name:   "instance change invalidates repo prune",
			mutate: func(c *v1.Config) { c.Instance = "inst2" },
			key:    pruneKey,
			want:   false,
		},
		{
			name:   "instance change keeps collect_garbage unchanged",
			mutate: func(c *v1.Config) { c.Instance = "inst2" },
			key:    gcKey,
			want:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			updated := proto.Clone(baseCfg).(*v1.Config)
			tc.mutate(updated)
			other := specMap(t, updated)
			if got := base[tc.key].sameConfig(other[tc.key]); got != tc.want {
				t.Fatalf("sameConfig(%+v) = %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}

func TestValidateTaskForConfig(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	repo1 := &v1.Repo{Id: "repo1", Guid: "guid-1"}
	repo2 := &v1.Repo{Id: "repo2", Guid: "guid-2"}
	plan1 := &v1.Plan{Id: "plan1", Repo: "repo1"}

	baseCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{plan1},
	}
	movedPlanCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{{Id: "plan1", Repo: "repo2"}},
	}
	noPlanCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}

	cases := []struct {
		name    string
		task    tasks.Task
		cfg     *v1.Config
		wantErr error
		anyErr  bool
	}{
		{name: "nil task", task: nil, cfg: baseCfg, anyErr: true},
		{name: "nil config", task: tasks.NewCollectGarbageTask(nil), cfg: nil, anyErr: true},
		{name: "global collect_garbage", task: tasks.NewCollectGarbageTask(nil), cfg: baseCfg},
		{name: "valid backup", task: tasks.NewOneoffBackupTask(repo1, plan1, fixedNow, false), cfg: baseCfg},
		{name: "system plan prune", task: tasks.NewPruneTask(repo1, tasks.PlanForSystemTasks, true), cfg: baseCfg},
		{name: "missing repo", task: tasks.NewCheckTask(&v1.Repo{Id: "gone", Guid: "guid-x"}, tasks.PlanForSystemTasks, true), cfg: baseCfg, wantErr: ErrRepoNotFound},
		{name: "repo guid mismatch", task: tasks.NewCheckTask(&v1.Repo{Id: "repo1", Guid: "other-guid"}, tasks.PlanForSystemTasks, true), cfg: baseCfg, wantErr: ErrRepoNotFound},
		{name: "missing plan", task: tasks.NewOneoffBackupTask(repo1, &v1.Plan{Id: "deleted-plan", Repo: "repo1"}, fixedNow, false), cfg: baseCfg, wantErr: ErrPlanNotFound},
		{name: "plan moved to another repo", task: tasks.NewOneoffBackupTask(repo1, plan1, fixedNow, false), cfg: movedPlanCfg, wantErr: ErrPlanNotFound},
		{name: "plan-optional restore survives deleted plan", task: tasks.NewOneoffRestoreTask(repo1, "plan1", 0, fixedNow, "snap1", "/", "/tmp/out"), cfg: noPlanCfg},
		{name: "plan-optional forget_snapshot survives deleted plan", task: tasks.NewOneoffForgetSnapshotTask(repo1, "plan1", 0, fixedNow, "snap1"), cfg: noPlanCfg},
		{name: "plan-optional run_command survives deleted plan", task: tasks.NewOneoffRunCommandTask(repo1, "plan1", 0, fixedNow, "snapshots"), cfg: noPlanCfg},
		{name: "plan-optional prune survives deleted plan", task: tasks.NewPruneTask(repo1, "plan1", true), cfg: noPlanCfg},
		{name: "plan-optional check survives deleted plan", task: tasks.NewCheckTask(repo1, "plan1", true), cfg: noPlanCfg},
		{name: "plan-optional scheduled_forget survives deleted plan", task: tasks.NewScheduledForgetTask(repo1, "plan1", true), cfg: noPlanCfg},
		{name: "plan-optional stats survives deleted plan", task: tasks.NewStatsTask(repo1, "plan1", true), cfg: noPlanCfg},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateTaskForConfig(tc.task, tc.cfg)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("validateTaskForConfig() = %v, want %v", err, tc.wantErr)
				}
			case tc.anyErr:
				if err == nil {
					t.Fatal("validateTaskForConfig() = nil, want error")
				}
			default:
				if err != nil {
					t.Fatalf("validateTaskForConfig() = %v, want nil", err)
				}
			}
		})
	}
}
