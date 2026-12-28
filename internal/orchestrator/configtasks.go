package orchestrator

import (
	"errors"
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

// managedTaskKey uniquely identifies a config-derived repeating task.
type managedTaskKey struct {
	taskType string
	targetID string
}

func (k managedTaskKey) String() string {
	if k.targetID == "" {
		return k.taskType
	}
	return k.taskType + ":" + k.targetID
}

// managedKeyCollectGarbage returns the canonical managed task key for garbage collection.
func managedKeyCollectGarbage() managedTaskKey {
	return managedTaskKey{taskType: tasks.TaskTypeCollectGarbage}
}

// managedKeyBackup returns the canonical managed task key for a plan's scheduled backup.
func managedKeyBackup(planID string) managedTaskKey {
	return managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: planID}
}

// managedKeyPrune returns the canonical managed task key for a repo's prune task.
func managedKeyPrune(repoID string) managedTaskKey {
	return managedTaskKey{taskType: tasks.TaskTypePrune, targetID: repoID}
}

// managedKeyCheck returns the canonical managed task key for a repo's check task.
func managedKeyCheck(repoID string) managedTaskKey {
	return managedTaskKey{taskType: tasks.TaskTypeCheck, targetID: repoID}
}

// managedKeyScheduledForget returns the canonical managed task key for a repo's scheduled forget task.
func managedKeyScheduledForget(repoID string) managedTaskKey {
	return managedTaskKey{taskType: tasks.TaskTypeScheduledForget, targetID: repoID}
}

// managedTaskSpec describes a repeating task derived from configuration.
type managedTaskSpec struct {
	Key      managedTaskKey
	Task     tasks.Task
	Priority int
}

// buildConfigTasks maps an active configuration (with pending repos already excluded)
// to the set of repeating tasks that the orchestrator should keep scheduled.
// gcTask is reused across reloads so CollectGarbageTask preserves its firstRun state.
func buildConfigTasks(cfg *v1.Config, gcTask *tasks.CollectGarbageTask) ([]managedTaskSpec, error) {
	if cfg == nil {
		return nil, nil
	}
	if gcTask == nil {
		gcTask = tasks.NewCollectGarbageTask(nil)
	}

	specs := []managedTaskSpec{
		{
			Key:      managedKeyCollectGarbage(),
			Task:     gcTask,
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
			Key:      managedKeyBackup(plan.GetId()),
			Task:     tasks.NewScheduledBackupTask(r, plan),
			Priority: tasks.TaskPriorityDefault,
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
				Key:      managedKeyPrune(r.GetId()),
				Task:     tasks.NewPruneTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityPrune,
			},
			managedTaskSpec{
				Key:      managedKeyCheck(r.GetId()),
				Task:     tasks.NewCheckTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityCheck,
			},
			managedTaskSpec{
				Key:      managedKeyScheduledForget(r.GetId()),
				Task:     tasks.NewScheduledForgetTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityForget,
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

// isTaskTargetUnchanged reports whether the repo and (when required) plan
// targeted by t are identical between oldCfg and newCfg.
func isTaskTargetUnchanged(t tasks.Task, oldCfg, newCfg *v1.Config) bool {
	if t == nil || oldCfg == nil || newCfg == nil {
		return false
	}
	if repoID := t.RepoID(); repoID != "" {
		oldRepo := config.FindRepo(oldCfg, repoID)
		newRepo := config.FindRepo(newCfg, repoID)
		if oldRepo == nil || newRepo == nil || !proto.Equal(oldRepo, newRepo) {
			return false
		}
	}
	if t.RequiresPlanInConfig() {
		planID := t.PlanID()
		oldPlan := config.FindPlan(oldCfg, planID)
		newPlan := config.FindPlan(newCfg, planID)
		if oldPlan == nil || newPlan == nil || !proto.Equal(oldPlan, newPlan) {
			return false
		}
	}
	return true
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
