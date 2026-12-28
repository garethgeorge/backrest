package tasks

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"go.uber.org/zap"
)

func NewOneoffForgetSnapshotTask(repo *v1.Repo, planID string, flowID int64, at time.Time, snapshotID string) Task {
	var t *GenericOneoffTask
	t = &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:     TaskTypeForgetSnapshot,
			TaskName:     fmt.Sprintf("forget snapshot %q for plan %q in repo %q", snapshotID, planID, repo.Id),
			TaskRepo:     repo,
			TaskPlanID:   planID,
			PlanOptional: true,
		},
		FlowID: flowID,
		RunAt:  at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationForget{},
		},
		Do: func(ctx context.Context, op *v1.Operation, taskRunner TaskRunner) error {
			forgetOp := op.GetOperationForget()
			if forgetOp == nil {
				panic("forget task with non-forget operation")
			}

			return NotifyError(ctx, taskRunner, t.Name(), forgetSnapshotHelper(ctx, t, op, taskRunner, snapshotID))
		},
	}
	return t
}

func forgetSnapshotHelper(ctx context.Context, t Task, op *v1.Operation, taskRunner TaskRunner, snapshotID string) error {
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

	if err := taskRunner.ScheduleTask(NewOneoffIndexSnapshotsTask(t.Repo(), time.Now()), TaskPriorityIndexSnapshots); err != nil {
		taskRunner.Logger(ctx).Error("schedule index snapshots task", zap.Error(err))
	}
	if op != nil {
		if err := taskRunner.DeleteOperation(op.Id); err != nil {
			taskRunner.Logger(ctx).Warn("delete forget snapshot operation", zap.Error(err))
		}
	}
	return nil
}
