package tasks

import (
	"context"
	"fmt"
	"io"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

type CheckTask struct {
	BaseTask
}

type ScheduledCheckTask struct {
	*CheckTask
}

var (
	_ Task          = &CheckTask{}
	_ RecurringTask = &ScheduledCheckTask{}
)

func NewOneoffCheckTask(repo *v1.Repo, planID string) Task {
	return &CheckTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeCheck,
			TaskName:   fmt.Sprintf("check for repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: planID,
		},
	}
}

func NewScheduledCheckTask(repo *v1.Repo, planID string) RecurringTask {
	return &ScheduledCheckTask{
		CheckTask: &CheckTask{
			BaseTask: BaseTask{
				TaskType:   TaskTypeCheck,
				TaskName:   fmt.Sprintf("check for repo %q", repo.Id),
				TaskRepo:   repo,
				TaskPlanID: planID,
			},
		},
	}
}

func (t *CheckTask) NewOperation() *v1.Operation {
	return &v1.Operation{
		Op: &v1.Operation_OperationCheck{},
	}
}

func (t *ScheduledCheckTask) NextRun(now time.Time, sc ScheduleContext) (time.Time, error) {
	return resolveRepoTaskSchedule(
		sc, t.RepoID(), "check", true,
		func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationCheck); return ok },
		func(r *v1.Repo) *v1.Schedule { return r.GetCheckPolicy().GetSchedule() },
		now,
	)
}

func (t *CheckTask) Run(ctx context.Context, op *v1.Operation, runner TaskRunner) error {
	return runRepoLogrefTask(
		ctx, runner, t, op,
		v1.Hook_CONDITION_CHECK_START,
		v1.Hook_CONDITION_CHECK_ERROR,
		v1.Hook_CONDITION_CHECK_SUCCESS,
		"check",
		"execute check success hooks",
		func(op *v1.Operation, liveID string) {
			op.Op = &v1.Operation_OperationCheck{
				OperationCheck: &v1.OperationCheck{OutputLogref: liveID},
			}
		},
		func(repo RepoOrchestrator, w io.Writer) error {
			return repo.Check(ctx, w)
		},
		nil,
	)
}
