package orchestrator

import (
	"errors"
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

// ManagedTaskKey uniquely identifies a config-derived repeating task.
type ManagedTaskKey struct {
	TaskType string
	RepoID   string
	PlanID   string
}

func (k ManagedTaskKey) String() string {
	switch k.TaskType {
	case tasks.TaskTypeCollectGarbage:
		return tasks.TaskTypeCollectGarbage
	case tasks.TaskTypeBackup:
		return "backup:" + k.PlanID
	default:
		return k.TaskType + ":" + k.RepoID
	}
}

// ManagedKeyCollectGarbage returns the canonical managed task key for garbage collection.
func ManagedKeyCollectGarbage() ManagedTaskKey {
	return ManagedTaskKey{TaskType: tasks.TaskTypeCollectGarbage}
}

// ManagedKeyBackup returns the canonical managed task key for a plan's scheduled backup.
func ManagedKeyBackup(planID string) ManagedTaskKey {
	return ManagedTaskKey{TaskType: tasks.TaskTypeBackup, PlanID: planID}
}

// ManagedKeyPrune returns the canonical managed task key for a repo's prune task.
func ManagedKeyPrune(repoID string) ManagedTaskKey {
	return ManagedTaskKey{TaskType: tasks.TaskTypePrune, RepoID: repoID}
}

// ManagedKeyCheck returns the canonical managed task key for a repo's check task.
func ManagedKeyCheck(repoID string) ManagedTaskKey {
	return ManagedTaskKey{TaskType: tasks.TaskTypeCheck, RepoID: repoID}
}

// ManagedKeyScheduledForget returns the canonical managed task key for a repo's scheduled forget task.
func ManagedKeyScheduledForget(repoID string) ManagedTaskKey {
	return ManagedTaskKey{TaskType: tasks.TaskTypeScheduledForget, RepoID: repoID}
}

// ManagedTaskSpec describes a repeating task derived from configuration.
type ManagedTaskSpec struct {
	Key      ManagedTaskKey
	Task     tasks.Task
	Priority int
}

// BuildConfigTasks maps an active configuration (with pending repos already excluded)
// to the set of repeating tasks that the orchestrator should keep scheduled.
func BuildConfigTasks(cfg *v1.Config, logStore *logstore.LogStore) ([]ManagedTaskSpec, error) {
	if cfg == nil {
		return nil, nil
	}

	specs := []ManagedTaskSpec{
		{
			Key:      ManagedKeyCollectGarbage(),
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
		specs = append(specs, ManagedTaskSpec{
			Key:      ManagedKeyBackup(plan.GetId()),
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
			ManagedTaskSpec{
				Key:      ManagedKeyPrune(r.GetId()),
				Task:     tasks.NewPruneTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityPrune,
			},
			ManagedTaskSpec{
				Key:      ManagedKeyCheck(r.GetId()),
				Task:     tasks.NewCheckTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityCheck,
			},
			ManagedTaskSpec{
				Key:      ManagedKeyScheduledForget(r.GetId()),
				Task:     tasks.NewScheduledForgetTask(r, tasks.PlanForSystemTasks, false),
				Priority: tasks.TaskPriorityForget,
			},
		)
	}

	return specs, nil
}

// ValidateTaskForConfig verifies that a queued or retried task's target repo
// and plan still exist and match the task's captured metadata.
func ValidateTaskForConfig(t tasks.Task, cfg *v1.Config) error {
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

	planID := t.PlanID()
	needsPlan := !tasks.IsSyntheticPlanID(planID)
	if pr, ok := t.(interface{ RequiresPlanInConfig() bool }); ok {
		needsPlan = pr.RequiresPlanInConfig()
	}
	if needsPlan {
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

// SyncMetricSeries pre-registers metric series at zero for the tasks backrest
// schedules automatically, so the first run after startup is observable by
// rate()/increase() queries (#1341), and drops series for removed repos/plans.
func SyncMetricSeries(cfg *v1.Config) {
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
