package tasks

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

const unlockTimeout = 60 * time.Second

// NewOneoffUnlockTask removes stale locks from a repo, giving up when the repo does not answer in time.
func NewOneoffUnlockTask(repo *v1.Repo, at time.Time) Task {
	return &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeUnlock,
			TaskName:   fmt.Sprintf("unlock repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: PlanForSystemTasks,
		},
		RunAt: at,
		Do: func(ctx context.Context, st ScheduledTask, taskRunner TaskRunner) error {
			repoOrch, err := taskRunner.GetRepoOrchestrator(st.Task.RepoID())
			if err != nil {
				return fmt.Errorf("couldn't get repo %q: %w", st.Task.RepoID(), err)
			}

			ctx, cancel := context.WithTimeout(ctx, unlockTimeout)
			defer cancel()
			if err := repoOrch.Unlock(ctx); err != nil {
				return fmt.Errorf("unlock repo %q: %w", st.Task.RepoID(), err)
			}
			return nil
		},
	}
}
