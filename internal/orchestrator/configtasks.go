package orchestrator

import (
	"errors"
	"fmt"
	"slices"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// managedTaskKey uniquely identifies a config-derived repeating task.
type managedTaskKey struct {
	taskType string
	targetID string
}

// managedTaskSpec describes a repeating task derived from configuration along
// with the config inputs that determine whether an existing Task can be carried
// forward across reloads.
type managedTaskSpec struct {
	Key      managedTaskKey
	Task     tasks.Task
	Priority int
	// Config inputs that determine Task identity (all zero for CollectGarbageTask).
	instance string
	repo     *v1.Repo
	plan     *v1.Plan
}

func (a managedTaskSpec) sameConfig(b managedTaskSpec) bool {
	return a.instance == b.instance && proto.Equal(a.repo, b.repo) && proto.Equal(a.plan, b.plan)
}

type pendingInitTaskFactory func(repo *v1.Repo, allowInit bool) tasks.Task

// isPendingRepo reports whether r is still waiting for GUID discovery or
// initialization.
func isPendingRepo(r *v1.Repo) bool {
	return r != nil && r.GetGuid() == ""
}

// localPendingRepos returns deep clones of local repos in cfg that are still
// waiting for GUID discovery or initialization (empty Guid and empty
// OriginInstanceId).
func localPendingRepos(cfg *v1.Config) []*v1.Repo {
	if cfg == nil {
		return nil
	}
	var pending []*v1.Repo
	for _, r := range cfg.GetRepos() {
		if isPendingRepo(r) && r.GetOriginInstanceId() == "" {
			pending = append(pending, proto.Clone(r).(*v1.Repo))
		}
	}
	return pending
}

// withoutPendingRepos returns a copy of cfg without repos still waiting for
// GUID discovery or initialization, and the plans that use them.
func withoutPendingRepos(cfg *v1.Config) *v1.Config {
	if cfg == nil {
		return nil
	}
	pending := map[string]bool{}
	for _, r := range cfg.Repos {
		if isPendingRepo(r) {
			pending[r.Id] = true
		}
	}
	if len(pending) == 0 {
		return cfg
	}
	cfg = proto.Clone(cfg).(*v1.Config)
	cfg.Repos = slices.DeleteFunc(cfg.Repos, func(r *v1.Repo) bool { return pending[r.Id] })
	cfg.Plans = slices.DeleteFunc(cfg.Plans, func(p *v1.Plan) bool {
		if pending[p.Repo] {
			zap.L().Warn("skipping plan until its repo is initialized", zap.String("plan", p.Id), zap.String("repo", p.Repo))
			return true
		}
		return false
	})
	return cfg
}

func cloneRepos(repos []*v1.Repo) []*v1.Repo {
	if len(repos) == 0 {
		return nil
	}
	out := make([]*v1.Repo, len(repos))
	for i, r := range repos {
		out[i] = proto.Clone(r).(*v1.Repo)
	}
	return out
}

func reposEqual(a, b []*v1.Repo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !proto.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func findRepoByID(repos []*v1.Repo, repoID string) *v1.Repo {
	for _, r := range repos {
		if r.GetId() == repoID {
			return r
		}
	}
	return nil
}

func isPendingInitializeTask(t tasks.Task) bool {
	return t != nil && t.Type() == tasks.TaskTypeInitialize && (t.Repo() == nil || t.Repo().GetGuid() == "")
}

// buildConfigTasks maps an active configuration (with pending repos already
// excluded) and local pending repos to a deterministic list of managed task specs.
func buildConfigTasks(
	cfg *v1.Config,
	pendingRepos []*v1.Repo,
	logStore *logstore.LogStore,
	newPendingInit pendingInitTaskFactory,
) ([]managedTaskSpec, error) {
	if cfg == nil {
		return nil, nil
	}

	instance := cfg.GetInstance()
	specs := []managedTaskSpec{
		{
			Key:      managedTaskKey{taskType: tasks.TaskTypeCollectGarbage},
			Task:     tasks.NewCollectGarbageTask(logStore),
			Priority: tasks.TaskPriorityDefault,
		},
	}

	repoByID := make(map[string]*v1.Repo, len(cfg.GetRepos()))
	for _, r := range cfg.GetRepos() {
		repoByID[r.GetId()] = r
	}

	for _, plan := range cfg.GetPlans() {
		r := repoByID[plan.Repo]
		if r == nil {
			return nil, fmt.Errorf("repo %q not found for plan %q", plan.Repo, plan.Id)
		}
		specs = append(specs, managedTaskSpec{
			Key:      managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: plan.GetId()},
			Task:     tasks.NewScheduledBackupTask(r, plan),
			Priority: tasks.TaskPriorityDefault,
			instance: instance,
			repo:     r,
			plan:     plan,
		})
	}

	for _, r := range cfg.GetRepos() {
		// Skip repos managed by a remote instance; the remote instance's
		// orchestrator owns prune/check/forget scheduling for those.
		if r.GetOriginInstanceId() != "" {
			continue
		}
		specs = append(specs,
			managedTaskSpec{
				Key:      managedTaskKey{taskType: tasks.TaskTypePrune, targetID: r.GetId()},
				Task:     tasks.NewPruneTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityPrune,
				instance: instance,
				repo:     r,
			},
			managedTaskSpec{
				Key:      managedTaskKey{taskType: tasks.TaskTypeCheck, targetID: r.GetId()},
				Task:     tasks.NewCheckTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityCheck,
				instance: instance,
				repo:     r,
			},
			managedTaskSpec{
				Key:      managedTaskKey{taskType: tasks.TaskTypeScheduledForget, targetID: r.GetId()},
				Task:     tasks.NewScheduledForgetTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityForget,
				instance: instance,
				repo:     r,
			},
		)
		if config.IsLegacyPlaceholderGUID(r) {
			var task tasks.Task
			if newPendingInit != nil {
				task = newPendingInit(r, false)
			} else {
				task = tasks.NewPendingInitializeTask(
					r,
					false,
					tasks.DefaultInitializeRetryBackoff,
					tasks.DefaultInitializeMaxBackoff,
					nil,
				)
			}
			specs = append(specs, managedTaskSpec{
				Key:      managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: r.GetId()},
				Task:     task,
				Priority: tasks.TaskPriorityDefault,
				instance: instance,
				repo:     r,
			})
		}
	}

	for _, pendingRepo := range pendingRepos {
		if !isPendingRepo(pendingRepo) || pendingRepo.GetOriginInstanceId() != "" {
			continue
		}
		var task tasks.Task
		if newPendingInit != nil {
			task = newPendingInit(pendingRepo, pendingRepo.GetAutoInitialize())
		} else {
			task = tasks.NewPendingInitializeTask(
				pendingRepo,
				pendingRepo.GetAutoInitialize(),
				tasks.DefaultInitializeRetryBackoff,
				tasks.DefaultInitializeMaxBackoff,
				nil,
			)
		}
		specs = append(specs, managedTaskSpec{
			Key:      managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: pendingRepo.GetId()},
			Task:     task,
			Priority: tasks.TaskPriorityDefault,
			instance: instance,
			repo:     pendingRepo,
		})
	}

	return specs, nil
}

// validateTaskForConfig verifies that a queued or retried task's target repo
// and plan still exist and match the task's captured metadata.
func validateTaskForConfig(t tasks.Task, cfg *v1.Config, pendingRepos []*v1.Repo) error {
	if t == nil {
		return errors.New("nil task")
	}
	if cfg == nil {
		return errors.New("nil config")
	}

	repoID := t.RepoID()
	if isPendingInitializeTask(t) {
		pendingRepo := findRepoByID(pendingRepos, repoID)
		if pendingRepo == nil {
			return fmt.Errorf("%w: pending repo %q", ErrRepoNotFound, repoID)
		}
		if !proto.Equal(t.Repo(), pendingRepo) {
			return fmt.Errorf("%w: pending repo %q configuration changed", ErrRepoNotFound, repoID)
		}
		return nil
	}

	if repoID != "" {
		targetRepo := config.FindRepo(cfg, repoID)
		if targetRepo == nil {
			return fmt.Errorf("%w: %q", ErrRepoNotFound, repoID)
		}
		if taskRepo := t.Repo(); taskRepo != nil && taskRepo.GetGuid() != "" && targetRepo.GetGuid() != "" && taskRepo.GetGuid() != targetRepo.GetGuid() {
			return fmt.Errorf("%w: repo %q guid changed", ErrRepoNotFound, repoID)
		}
	}

	if t.RequiresPlanInConfig() {
		planID := t.PlanID()
		plan := config.FindPlan(cfg, planID)
		if plan == nil {
			return fmt.Errorf("%w: %q", ErrPlanNotFound, planID)
		}
		if repoID != "" && plan.Repo != repoID {
			return fmt.Errorf("%w: plan %q repo changed from %q to %q", ErrPlanNotFound, planID, repoID, plan.Repo)
		}
	}

	return nil
}

// syncMetricSeries pre-registers metric series at zero for the tasks backrest
// schedules automatically, so the first run after startup is observable by
// rate()/increase() queries (#1341), and drops series for removed repos/plans.
func syncMetricSeries(cfg *v1.Config, pendingRepos []*v1.Repo) {
	var repoIDs, planIDs []string
	var expected []metric.TaskSeries
	for _, plan := range cfg.GetPlans() {
		planIDs = append(planIDs, plan.GetId())
		for _, taskType := range []string{tasks.TaskTypeBackup, tasks.TaskTypeForget} {
			expected = append(expected, metric.TaskSeries{RepoID: plan.GetRepo(), PlanID: plan.GetId(), TaskType: taskType})
		}
	}
	for _, r := range cfg.GetRepos() {
		repoIDs = append(repoIDs, r.GetId())
		if r.GetOriginInstanceId() != "" {
			continue // prune/check/forget are scheduled by the origin instance.
		}
		for _, taskType := range []string{tasks.TaskTypePrune, tasks.TaskTypeCheck, tasks.TaskTypeScheduledForget} {
			expected = append(expected, metric.TaskSeries{RepoID: r.GetId(), PlanID: tasks.PlanForSystemTasks, TaskType: taskType})
		}
		if config.IsLegacyPlaceholderGUID(r) {
			expected = append(expected, metric.TaskSeries{RepoID: r.GetId(), PlanID: tasks.PlanForSystemTasks, TaskType: tasks.TaskTypeInitialize})
		}
	}
	for _, r := range pendingRepos {
		if !isPendingRepo(r) || r.GetOriginInstanceId() != "" {
			continue
		}
		repoIDs = append(repoIDs, r.GetId())
		expected = append(expected, metric.TaskSeries{RepoID: r.GetId(), PlanID: tasks.PlanForSystemTasks, TaskType: tasks.TaskTypeInitialize})
	}
	metric.GetRegistry().SyncTaskSeries(repoIDs, planIDs, []string{tasks.PlanForSystemTasks}, expected)
}
