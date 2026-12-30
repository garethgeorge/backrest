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
	force  bool
	didRun bool
}

func NewCheckTask(repo *v1.Repo, planID string, force bool) Task {
	return &CheckTask{
		BaseTask: BaseTask{
			TaskType:     TaskTypeCheck,
			TaskName:     fmt.Sprintf("check for repo %q", repo.Id),
			TaskRepo:     repo,
			TaskPlanID:   planID,
			PlanOptional: true,
		},
		force: force,
	}
}

func (t *CheckTask) Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error) {
	if t.force {
		if t.didRun {
			return NeverScheduledTask, nil
		}
		t.didRun = true
		return ScheduledTask{
			RunAt: now,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationCheck{},
			},
		}, nil
	}

	runAt, err := resolveRepoTaskSchedule(sctx, repoTaskScheduleSpec{
		repoID:         t.RepoID(),
		taskLabel:      "check",
		instanceScoped: true,
		matchOp:        func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationCheck); return ok },
		getSchedule:    func(r *v1.Repo) *v1.Schedule { return r.GetCheckPolicy().GetSchedule() },
	}, now)
	if err != nil || runAt.IsZero() {
		return NeverScheduledTask, err
	}

	return ScheduledTask{
		RunAt: runAt,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationCheck{},
		},
	}, nil
}

func (t *CheckTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	return runRepoLogrefTask(ctx, runner, repoLogrefTaskSpec{
		task:              t,
		op:                st.Op,
		startHook:         v1.Hook_CONDITION_CHECK_START,
		errorHook:         v1.Hook_CONDITION_CHECK_ERROR,
		successHook:       v1.Hook_CONDITION_CHECK_SUCCESS,
		label:             "check",
		successHookErrMsg: "execute check success hooks",
		attachLogref: func(op *v1.Operation, liveID string) {
			op.Op = &v1.Operation_OperationCheck{
				OperationCheck: &v1.OperationCheck{OutputLogref: liveID},
			}
		},
		exec: func(repo RepoOrchestrator, w io.Writer) error {
			return repo.Check(ctx, w)
		},
	})
}
