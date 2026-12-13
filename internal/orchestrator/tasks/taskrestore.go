package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"go.uber.org/zap"
)

func NewOneoffRestoreTask(repo *v1.Repo, planID string, flowID int64, at time.Time, snapshotID, path, target string) Task {
	var t *GenericOneoffTask
	t = &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:     TaskTypeRestore,
			TaskName:     fmt.Sprintf("restore snapshot %q in repo %q", snapshotID, repo.Id),
			TaskRepo:     repo,
			TaskPlanID:   planID,
			PlanOptional: true,
		},
		FlowID: flowID,
		RunAt:  at,
		ProtoOp: &v1.Operation{
			SnapshotId: snapshotID,
			Op: &v1.Operation_OperationRestore{
				OperationRestore: &v1.OperationRestore{
					Path:   path,
					Target: target,
				},
			},
		},
		Do: func(ctx context.Context, op *v1.Operation, taskRunner TaskRunner) error {
			return NotifyError(ctx, taskRunner, t.Name(), restoreHelper(ctx, t, op, taskRunner, snapshotID, path, target))
		},
	}
	return t
}

func restoreHelper(ctx context.Context, t Task, op *v1.Operation, taskRunner TaskRunner, snapshotID, path, target string) error {
	if snapshotID == "" || path == "" || target == "" {
		return errors.New("snapshotID, path, and target are required")
	}

	restoreOp := op.GetOperationRestore()
	if restoreOp == nil {
		return errors.New("operation is not a restore operation")
	}

	repo, err := taskRunner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return fmt.Errorf("couldn't get repo %q: %w", t.RepoID(), err)
	}

	updater := newDebouncedOpUpdater(time.Second, func() error {
		return taskRunner.UpdateOperation(op)
	}, func(err error) {
		zap.S().Errorf("failed to update oplog with progress for restore: %v", err)
	})
	summary, err := repo.Restore(ctx, snapshotID, path, target, func(entry *v1.RestoreProgressEntry) {
		updater.BeforeMutate()
		restoreOp.LastStatus = entry
		updater.MaybeFlush()
	})
	updater.Wait()

	if err != nil {
		return err
	}
	restoreOp.LastStatus = summary

	return nil
}
