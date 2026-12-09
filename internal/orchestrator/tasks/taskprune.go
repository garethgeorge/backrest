package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"go.uber.org/zap"
)

type PruneTask struct {
	BaseTask
	oneoffAt time.Time // when set, a single run at this time rather than the repo's policy.
}

// NewPruneTask returns the recurring PruneTask for repo, scheduled by the repo's policy.
func NewPruneTask(repo *v1.Repo) Task {
	return &PruneTask{BaseTask: pruneTaskBase(repo)}
}

// NewOneoffPruneTask returns a PruneTask that runs once at `at`, regardless of the repo's policy.
func NewOneoffPruneTask(repo *v1.Repo, at time.Time) Task {
	return &PruneTask{BaseTask: pruneTaskBase(repo), oneoffAt: oneoffTime(at)}
}

func pruneTaskBase(repo *v1.Repo) BaseTask {
	return BaseTask{
		TaskType:   TaskTypePrune,
		TaskName:   fmt.Sprintf("prune repo %q", repo.Id),
		TaskRepo:   repo,
		TaskPlanID: PlanForSystemTasks,
	}
}

func (t *PruneTask) Next(now time.Time, runner TaskRunner) (ScheduledTask, error) {
	if !t.oneoffAt.IsZero() {
		return ScheduledTask{
			RunAt: t.oneoffAt,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationPrune{},
			},
		}, nil
	}

	repo, err := runner.GetRepo(t.RepoID())
	if err != nil {
		return ScheduledTask{}, fmt.Errorf("get repo %v: %w", t.RepoID(), err)
	}

	if repo.PrunePolicy.GetSchedule() == nil {
		return NeverScheduledTask, nil
	}

	var lastRan time.Time
	var foundBackup bool
	if err := runner.QueryOperations(oplog.Query{}.
		SetInstanceID(runner.InstanceID()). // note: this means that prune tasks run by remote instances are ignored.
		SetRepoGUID(repo.GetGuid()).
		SetReversed(true), func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			return nil
		}
		if _, ok := op.Op.(*v1.Operation_OperationPrune); ok && op.UnixTimeEndMs != 0 {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		if _, ok := op.Op.(*v1.Operation_OperationBackup); ok {
			foundBackup = true
		}
		return nil
	}); err != nil {
		return NeverScheduledTask, fmt.Errorf("finding last prune run time: %w", err)
	} else if !foundBackup {
		lastRan = now
	}

	runAt, err := protoutil.ResolveSchedule(repo.PrunePolicy.GetSchedule(), lastRan, now)
	if errors.Is(err, protoutil.ErrScheduleDisabled) {
		return NeverScheduledTask, nil
	} else if err != nil {
		return NeverScheduledTask, fmt.Errorf("resolve schedule: %w", err)
	}

	return ScheduledTask{
		RunAt: runAt,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationPrune{},
		},
	}, nil
}

func (t *PruneTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	op := st.Op

	// Helper to notify of errors during the setup phase
	notifyError := func(err error) error {
		return NotifyError(ctx, runner, t.Name(), err, v1.Hook_CONDITION_PRUNE_ERROR)
	}

	repo, err := runner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return notifyError(fmt.Errorf("couldn't get repo %q: %w", t.RepoID(), err))
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{
		v1.Hook_CONDITION_PRUNE_START,
	}, HookVars{}); err != nil {
		return notifyError(fmt.Errorf("prune start hook: %w", err))
	}

	err = repo.UnlockIfAutoEnabled(ctx)
	if err != nil {
		return notifyError(fmt.Errorf("auto unlock repo %q: %w", t.RepoID(), err))
	}

	opPrune := &v1.Operation_OperationPrune{
		OperationPrune: &v1.OperationPrune{},
	}
	op.Op = opPrune

	liveID, writer, err := runner.LogrefWriter()
	if err != nil {
		return notifyError(fmt.Errorf("create logref writer: %w", err))
	}
	defer writer.Close()
	opPrune.OperationPrune.OutputLogref = liveID

	if err := runner.UpdateOperation(op); err != nil {
		return notifyError(fmt.Errorf("update operation: %w", err))
	}

	err = repo.Prune(ctx, writer)
	if err != nil {
		return notifyError(fmt.Errorf("prune: %w", err))
	}

	if err := writer.Close(); err != nil {
		return notifyError(fmt.Errorf("close logref writer: %w", err))
	}

	// Run a stats task after a successful prune
	if err := runner.ScheduleTask(NewStatsTask(t.Repo()), TaskPriorityStats); err != nil {
		zap.L().Error("schedule stats task", zap.Error(err))
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{
		v1.Hook_CONDITION_PRUNE_SUCCESS,
	}, HookVars{}); err != nil {
		return PostCompletionHookError(runner.Logger(ctx), "execute prune end hooks", err)
	}

	return nil
}
