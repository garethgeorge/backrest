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
	force  bool
	didRun bool
}

func NewPruneTask(repo *v1.Repo, planID string, force bool) Task {
	return &PruneTask{
		BaseTask: BaseTask{
			TaskType:     TaskTypePrune,
			TaskName:     fmt.Sprintf("prune repo %q", repo.Id),
			TaskRepo:     repo,
			TaskPlanID:   planID,
			PlanOptional: true,
		},
		force: force,
	}
}

func (t *PruneTask) Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error) {
	if t.force {
		if t.didRun {
			return NeverScheduledTask, nil
		}
		t.didRun = true
		return ScheduledTask{
			RunAt: now,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationPrune{},
			},
		}, nil
	}

	runAt, err := resolveRepoTaskSchedule(sctx, repoTaskScheduleSpec{
		repoID:         t.RepoID(),
		taskLabel:      "prune",
		instanceScoped: true,
		matchOp:        func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationPrune); return ok },
		getSchedule:    func(r *v1.Repo) *v1.Schedule { return r.GetPrunePolicy().GetSchedule() },
	}, now)
	if err != nil || runAt.IsZero() {
		return NeverScheduledTask, err
	}

	return ScheduledTask{
		RunAt: runAt,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationPrune{},
		},
	}, nil
}

func (t *PruneTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	return runRepoLogrefTask(ctx, runner, repoLogrefTaskSpec{
		task:              t,
		op:                st.Op,
		startHook:         v1.Hook_CONDITION_PRUNE_START,
		errorHook:         v1.Hook_CONDITION_PRUNE_ERROR,
		successHook:       v1.Hook_CONDITION_PRUNE_SUCCESS,
		label:             "prune",
		successHookErrMsg: "execute prune end hooks",
		attachLogref: func(op *v1.Operation, liveID string) {
			op.Op = &v1.Operation_OperationPrune{
				OperationPrune: &v1.OperationPrune{OutputLogref: liveID},
			}
		},
		exec: func(repo RepoOrchestrator, w io.Writer) error {
			return repo.Prune(ctx, w)
		},
		postSuccess: func() {
			// Run a stats task after a successful prune
			if err := runner.ScheduleTask(NewStatsTask(t.Repo(), PlanForSystemTasks, false), TaskPriorityStats); err != nil {
				runner.Logger(ctx).Error("schedule stats task", zap.Error(err))
			}
		},
	})
}
