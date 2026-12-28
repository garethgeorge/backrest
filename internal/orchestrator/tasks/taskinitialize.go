package tasks

import (
	"context"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func NewOneoffInitializeTask(repo *v1.Repo, at time.Time) Task {
	return &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeInitialize,
			TaskName:   fmt.Sprintf("initialize repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: PlanForSystemTasks,
		},
		RunAt: at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationInitialize{
				OperationInitialize: &v1.OperationInitialize{},
			},
		},
		Do: func(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
			return NotifyError(ctx, runner, st.Task.Name(), initializeHelper(ctx, st, runner))
		},
	}
}

func initializeHelper(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	repo, err := runner.GetRepoOrchestrator(st.Task.RepoID())
	if err != nil {
		return fmt.Errorf("couldn't get repo %q: %w", st.Task.RepoID(), err)
	}

	opInit := st.Op.GetOperationInitialize()
	if opInit == nil {
		opInit = &v1.OperationInitialize{}
		st.Op.Op = &v1.Operation_OperationInitialize{OperationInitialize: opInit}
	}

	if err := runWithOutputLogref(runner, st.Op, func(id string) {
		opInit.OutputLogref = id
	}, func(writer io.Writer) error {
		if err := repo.Init(ctx, writer); err != nil {
			return fmt.Errorf("initialize repo %q: %w", st.Task.RepoID(), err)
		}
		return nil
	}); err != nil {
		return err
	}

	guid, err := repo.RepoGUID()
	if err != nil {
		return fmt.Errorf("get repo %q guid: %w", st.Task.RepoID(), err)
	}
	if guid == "" {
		return fmt.Errorf("get repo %q guid: empty guid", st.Task.RepoID())
	}
	st.Op.RepoGuid = guid

	return nil
}
