package tasks

import (
	"context"
	"fmt"
	"io"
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
			TaskScope:  v1.Hook_SCOPE_TASK,
		},
		RunAt: at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationUnlock{
				OperationUnlock: &v1.OperationUnlock{},
			},
		},
		Do: func(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
			if err := runner.AssertInScope(v1.Hook_SCOPE_TASK); err != nil {
				return err
			}
			return unlockHelper(ctx, st, runner)
		},
	}
}

func unlockHelper(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	repo, err := runner.GetRepoOrchestrator(st.Task.RepoID())
	if err != nil {
		return fmt.Errorf("couldn't get repo %q: %w", st.Task.RepoID(), err)
	}

	opUnlock := st.Op.GetOperationUnlock()
	if opUnlock == nil {
		opUnlock = &v1.OperationUnlock{}
		st.Op.Op = &v1.Operation_OperationUnlock{OperationUnlock: opUnlock}
	}

	ctx, cancel := context.WithTimeout(ctx, unlockTimeout)
	defer cancel()

	return runWithOutputLogref(runner, st.Op, func(id string) {
		opUnlock.OutputLogref = id
	}, func(writer io.Writer) error {
		if err := repo.Unlock(ctx, writer); err != nil {
			return fmt.Errorf("unlock repo %q: %w", st.Task.RepoID(), err)
		}
		return nil
	})
}
