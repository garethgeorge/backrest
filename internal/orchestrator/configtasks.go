package orchestrator

import (
	"errors"
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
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

// buildConfigTasks maps an active configuration (with pending repos already
// excluded) to a deterministic list of repeating managed task specs.
func buildConfigTasks(cfg *v1.Config, logStore *logstore.LogStore) ([]managedTaskSpec, error) {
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
	}

	return specs, nil
}

// validateTaskForConfig verifies that a queued or retried task's target repo
// and plan still exist and match the task's captured metadata.
func validateTaskForConfig(t tasks.Task, cfg *v1.Config) error {
	if t == nil {
		return errors.New("nil task")
	}
	if cfg == nil {
		return errors.New("nil config")
	}

	repoID := t.RepoID()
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
func syncMetricSeries(cfg *v1.Config) {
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
	}
	metric.GetRegistry().SyncTaskSeries(repoIDs, planIDs, []string{tasks.PlanForSystemTasks}, expected)
}
