package tasks

import (
	"context"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"go.uber.org/zap"
)

type PruneTask struct {
	BaseTask
}

type ScheduledPruneTask struct {
	*PruneTask
}

var (
	_ Task          = &PruneTask{}
	_ RecurringTask = &ScheduledPruneTask{}
)

func NewOneoffPruneTask(repo *v1.Repo, planID string) Task {
	return &PruneTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypePrune,
			TaskName:   fmt.Sprintf("prune repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: planID,
		},
	}
}

func NewScheduledPruneTask(repo *v1.Repo, planID string) RecurringTask {
	return &ScheduledPruneTask{
		PruneTask: &PruneTask{
			BaseTask: BaseTask{
				TaskType:   TaskTypePrune,
				TaskName:   fmt.Sprintf("prune repo %q", repo.Id),
				TaskRepo:   repo,
				TaskPlanID: planID,
			},
		},
	}
}

func (t *PruneTask) NewOperation() *v1.Operation {
	return &v1.Operation{
		Op: &v1.Operation_OperationPrune{},
	}
}

func (t *ScheduledPruneTask) NextRun(now time.Time, sc ScheduleContext) (time.Time, error) {
	return resolveRepoTaskSchedule(
		sc, t.RepoID(), "prune", true,
		func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationPrune); return ok },
		func(r *v1.Repo) *v1.Schedule { return r.GetPrunePolicy().GetSchedule() },
		now,
	)
}

func (t *PruneTask) Run(ctx context.Context, op *v1.Operation, runner TaskRunner) error {
	return runRepoLogrefTask(
		ctx, runner, t, op,
		v1.Hook_CONDITION_PRUNE_START,
		v1.Hook_CONDITION_PRUNE_ERROR,
		v1.Hook_CONDITION_PRUNE_SUCCESS,
		"prune",
		"execute prune end hooks",
		func(op *v1.Operation, liveID string) {
			op.Op = &v1.Operation_OperationPrune{
				OperationPrune: &v1.OperationPrune{OutputLogref: liveID},
			}
		},
		func(repo RepoOrchestrator, w io.Writer) error {
			return repo.Prune(ctx, w)
		},
		func() {
			// Run a stats task after a successful prune.
			if err := runner.ScheduleTask(NewRateLimitedStatsTask(t.Repo(), PlanForSystemTasks), TaskPriorityStats); err != nil {
				zap.L().Error("schedule stats task", zap.Error(err))
			}
		},
	)
}
