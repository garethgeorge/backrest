package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/pkg/restic"
	"google.golang.org/protobuf/proto"
)

func TestWithoutPendingRepos(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		cfg         *v1.Config
		wantSamePtr bool
		wantRepoIDs []string
		wantPlanIDs []string
	}{
		{
			name:        "nil config",
			cfg:         nil,
			wantSamePtr: true,
		},
		{
			name: "no pending repos returns original pointer",
			cfg: &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{{Id: "r1", Guid: "g1"}},
				Plans:    []*v1.Plan{{Id: "p1", Repo: "r1"}},
			},
			wantSamePtr: true,
			wantRepoIDs: []string{"r1"},
			wantPlanIDs: []string{"p1"},
		},
		{
			name: "filters pending repos and dependent plans without mutating input",
			cfg: &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{{Id: "r1", Guid: "g1"}, {Id: "r2"}},
				Plans:    []*v1.Plan{{Id: "p1", Repo: "r1"}, {Id: "p2", Repo: "r2"}},
			},
			wantSamePtr: false,
			wantRepoIDs: []string{"r1"},
			wantPlanIDs: []string{"p1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			origRepos, origPlans := 0, 0
			if tc.cfg != nil {
				origRepos, origPlans = len(tc.cfg.Repos), len(tc.cfg.Plans)
			}

			got := withoutPendingRepos(tc.cfg)
			if (got == tc.cfg) != tc.wantSamePtr {
				t.Fatalf("same pointer = %v, want %v", got == tc.cfg, tc.wantSamePtr)
			}
			if tc.cfg != nil && (len(tc.cfg.Repos) != origRepos || len(tc.cfg.Plans) != origPlans) {
				t.Fatalf("input mutated: repos=%d plans=%d", len(tc.cfg.Repos), len(tc.cfg.Plans))
			}
			if got == nil {
				return
			}
			if len(got.Repos) != len(tc.wantRepoIDs) || len(got.Plans) != len(tc.wantPlanIDs) {
				t.Fatalf("got repos=%+v plans=%+v, want repos=%v plans=%v", got.Repos, got.Plans, tc.wantRepoIDs, tc.wantPlanIDs)
			}
			for i, id := range tc.wantRepoIDs {
				if got.Repos[i].Id != id {
					t.Fatalf("got.Repos[%d].Id = %q, want %q", i, got.Repos[i].Id, id)
				}
			}
			for i, id := range tc.wantPlanIDs {
				if got.Plans[i].Id != id {
					t.Fatalf("got.Plans[%d].Id = %q, want %q", i, got.Plans[i].Id, id)
				}
			}
		})
	}
}

func TestBuildConfigTasks(t *testing.T) {
	t.Parallel()

	repo1 := &v1.Repo{Id: "repo1", Guid: "guid-1"}
	remoteRepo := &v1.Repo{Id: "remote", Guid: "guid-r", OriginInstanceId: "peer-1"}
	pendingLocal := &v1.Repo{Id: "pending1", Uri: "/tmp/pending1", AutoInitialize: true}
	pendingRemote := &v1.Repo{Id: "pending-remote", Uri: "http://peer", OriginInstanceId: "peer-1"}
	plan1 := &v1.Plan{Id: "plan1", Repo: "repo1"}

	gcKey := managedTaskKey{taskType: tasks.TaskTypeCollectGarbage}
	planKey := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}
	pruneKey := managedTaskKey{taskType: tasks.TaskTypePrune, targetID: "repo1"}
	checkKey := managedTaskKey{taskType: tasks.TaskTypeCheck, targetID: "repo1"}
	forgetKey := managedTaskKey{taskType: tasks.TaskTypeScheduledForget, targetID: "repo1"}
	initKey := managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "pending1"}

	cases := []struct {
		name         string
		cfg          *v1.Config
		pendingRepos []*v1.Repo
		wantOrder    []managedTaskKey
		wantPrios    map[managedTaskKey]int
		wantErr      bool
	}{
		{
			name: "nil config returns nil",
			cfg:  nil,
		},
		{
			name: "local repo, plan, and pending repo scheduled in deterministic order, remote repos skipped",
			cfg: &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{repo1, remoteRepo},
				Plans:    []*v1.Plan{plan1},
			},
			pendingRepos: []*v1.Repo{pendingLocal, pendingRemote},
			wantOrder:    []managedTaskKey{gcKey, planKey, pruneKey, checkKey, forgetKey, initKey},
			wantPrios: map[managedTaskKey]int{
				gcKey:     tasks.TaskPriorityDefault,
				planKey:   tasks.TaskPriorityDefault,
				pruneKey:  tasks.TaskPriorityPrune,
				checkKey:  tasks.TaskPriorityCheck,
				forgetKey: tasks.TaskPriorityForget,
				initKey:   tasks.TaskPriorityDefault,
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
			specs, err := buildConfigTasks(tc.cfg, tc.pendingRepos, nil, 0, 0)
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
				wantPolicy := schedulePeriodic
				if wantKey.taskType == tasks.TaskTypeInitialize {
					wantPolicy = scheduleOneShot
				}
				if specs[i].Policy != wantPolicy {
					t.Fatalf("spec[%d].Policy = %v, want %v", i, specs[i].Policy, wantPolicy)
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
	basePending := []*v1.Repo{
		{Id: "pending1", Uri: "/tmp/p1", AutoInitialize: false},
	}
	specMap := func(t *testing.T, cfg *v1.Config, pending []*v1.Repo) map[managedTaskKey]managedTaskSpec {
		t.Helper()
		specs, err := buildConfigTasks(cfg, pending, nil, 0, 0)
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
	initKey := managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "pending1"}

	base := specMap(t, baseCfg, basePending)

	cases := []struct {
		name   string
		mutate func(*v1.Config, []*v1.Repo)
		key    managedTaskKey
		want   bool
	}{
		{
			name:   "modno bump keeps plan unchanged",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Modno++ },
			key:    planKey,
			want:   true,
		},
		{
			name:   "modified plan paths invalidates plan",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Plans[0].Paths = []string{"/changed"} },
			key:    planKey,
			want:   false,
		},
		{
			name:   "modified plan paths keeps repo prune unchanged",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Plans[0].Paths = []string{"/changed"} },
			key:    pruneKey,
			want:   true,
		},
		{
			name:   "modified plan paths keeps pending repo init unchanged",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Plans[0].Paths = []string{"/changed"} },
			key:    initKey,
			want:   true,
		},
		{
			name:   "modified repo uri invalidates plan",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Repos[0].Uri = "/tmp/r2" },
			key:    planKey,
			want:   false,
		},
		{
			name:   "modified repo uri invalidates repo prune",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Repos[0].Uri = "/tmp/r2" },
			key:    pruneKey,
			want:   false,
		},
		{
			name:   "modified pending repo uri invalidates pending init",
			mutate: func(_ *v1.Config, p []*v1.Repo) { p[0].Uri = "/tmp/p2" },
			key:    initKey,
			want:   false,
		},
		{
			name:   "modified pending repo autoInitialize invalidates pending init",
			mutate: func(_ *v1.Config, p []*v1.Repo) { p[0].AutoInitialize = true },
			key:    initKey,
			want:   false,
		},
		{
			name:   "instance change invalidates plan",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Instance = "inst2" },
			key:    planKey,
			want:   false,
		},
		{
			name:   "instance change invalidates repo prune",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Instance = "inst2" },
			key:    pruneKey,
			want:   false,
		},
		{
			name:   "instance change invalidates pending init",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Instance = "inst2" },
			key:    initKey,
			want:   false,
		},
		{
			name:   "instance change keeps collect_garbage unchanged",
			mutate: func(c *v1.Config, _ []*v1.Repo) { c.Instance = "inst2" },
			key:    gcKey,
			want:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			updatedCfg := proto.Clone(baseCfg).(*v1.Config)
			updatedPending := cloneRepos(basePending)
			tc.mutate(updatedCfg, updatedPending)
			other := specMap(t, updatedCfg, updatedPending)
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

type nonExistentRepoStub struct {
	tasks.RepoOrchestrator
	initCalls int
}

func (r *nonExistentRepoStub) Exists(context.Context) error {
	return restic.ErrRepoNotFound
}

func (r *nonExistentRepoStub) Init(context.Context, io.Writer) error {
	r.initCalls++
	return nil
}

type initProbeRunnerStub struct {
	tasks.TaskRunner
	repo tasks.RepoOrchestrator
}

func (r *initProbeRunnerStub) RepoOrchestratorFor(*v1.Repo) (tasks.RepoOrchestrator, error) {
	return r.repo, nil
}

func TestBuildConfigTasks_LegacyPlaceholderGUIDSchedulesDiscoveryOnlyInit(t *testing.T) {
	t.Parallel()

	placeholderFor := func(id string) string {
		sum := sha256.Sum256([]byte(id))
		return hex.EncodeToString(sum[:])
	}

	localLegacy := &v1.Repo{Id: "local-legacy", Guid: placeholderFor("local-legacy"), Uri: "/tmp/legacy", AutoInitialize: true}
	remoteLegacy := &v1.Repo{Id: "remote-legacy", Guid: placeholderFor("remote-legacy"), Uri: "/tmp/remote", OriginInstanceId: "peer-1"}
	normalRepo := &v1.Repo{Id: "normal", Guid: "real-guid-1234", Uri: "/tmp/normal"}

	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{localLegacy, remoteLegacy, normalRepo},
	}

	specs, err := buildConfigTasks(cfg, nil, nil, 0, 0)
	if err != nil {
		t.Fatalf("buildConfigTasks: %v", err)
	}

	byKey := make(map[managedTaskKey]managedTaskSpec, len(specs))
	for _, sp := range specs {
		byKey[sp.Key] = sp
	}

	initSpec, hasInit := byKey[managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "local-legacy"}]
	if !hasInit {
		t.Fatalf("expected TaskTypeInitialize spec for local legacy placeholder repo")
	}
	if _, ok := byKey[managedTaskKey{taskType: tasks.TaskTypePrune, targetID: "local-legacy"}]; !ok {
		t.Fatalf("expected local legacy placeholder repo to remain active with prune spec")
	}
	if _, ok := byKey[managedTaskKey{taskType: tasks.TaskTypeCheck, targetID: "local-legacy"}]; !ok {
		t.Fatalf("expected local legacy placeholder repo to remain active with check spec")
	}
	if _, ok := byKey[managedTaskKey{taskType: tasks.TaskTypeScheduledForget, targetID: "local-legacy"}]; !ok {
		t.Fatalf("expected local legacy placeholder repo to remain active with scheduled_forget spec")
	}

	repoStub := &nonExistentRepoStub{}
	runErr := initSpec.Task.Run(context.Background(), tasks.ScheduledTask{Task: initSpec.Task}, &initProbeRunnerStub{repo: repoStub})
	var retryErr *tasks.TaskRetryError
	if !errors.As(runErr, &retryErr) || !strings.Contains(runErr.Error(), "auto-initialize disabled") {
		t.Fatalf("expected discovery-only retry error with auto-initialize disabled, got %v", runErr)
	}
	if repoStub.initCalls != 0 {
		t.Fatalf("expected local-legacy init task not to call Init (allowInit=false), got %d calls", repoStub.initCalls)
	}

	if _, ok := byKey[managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "remote-legacy"}]; ok {
		t.Fatalf("did not expect TaskTypeInitialize spec for remote legacy placeholder repo")
	}
	if _, ok := byKey[managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "normal"}]; ok {
		t.Fatalf("did not expect TaskTypeInitialize spec for repo with real GUID")
	}
}
