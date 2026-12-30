package tasks

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"go.uber.org/zap"
)

func NewOneoffForgetSnapshotTask(repo *v1.Repo, planID string, flowID int64, at time.Time, snapshotID string) Task {
	return &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:     TaskTypeForgetSnapshot,
			TaskName:     fmt.Sprintf("forget snapshot %q for plan %q in repo %q", snapshotID, planID, repo.Id),
			TaskRepo:     repo,
			TaskPlanID:   planID,
			PlanOptional: true,
			TaskScope:    v1.Hook_SCOPE_TASK,
		},
		FlowID: flowID,
		RunAt:  at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationForget{},
		},
		Do: func(ctx context.Context, st ScheduledTask, taskRunner TaskRunner) error {
			op := st.Op
			forgetOp := op.GetOperationForget()
			if forgetOp == nil {
				panic("forget task with non-forget operation")
			}

			if err := taskRunner.AssertInScope(v1.Hook_SCOPE_TASK); err != nil {
				return err
			}
			return forgetSnapshotHelper(ctx, st, taskRunner, snapshotID)
		},
	}
}

func forgetSnapshotHelper(ctx context.Context, st ScheduledTask, taskRunner TaskRunner, snapshotID string) error {
	t := st.Task

	repo, err := taskRunner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return fmt.Errorf("get repo %q: %w", t.RepoID(), err)
	}

	err = repo.UnlockIfAutoEnabled(ctx)
	if err != nil {
		return fmt.Errorf("auto unlock repo %q: %w", t.RepoID(), err)
	}

	if err := repo.ForgetSnapshot(ctx, snapshotID); err != nil {
		return fmt.Errorf("forget %q: %w", snapshotID, err)
	}

	if err := taskRunner.AddFlowStep(NewOneoffIndexSnapshotsTask(t.Repo(), time.Now())); err != nil {
		taskRunner.Logger(ctx).Error("add index snapshots flow step", zap.Error(err))
	}
	if st.Op != nil {
		if err := taskRunner.DeleteOperation(st.Op.Id); err != nil {
			taskRunner.Logger(ctx).Warn("delete forget snapshot operation", zap.Error(err))
		}
	}
	return nil
}
