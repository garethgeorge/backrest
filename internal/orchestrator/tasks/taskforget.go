package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/hashicorp/go-multierror"
	"go.uber.org/zap"
)

// NewOneoffForgetTask creates a per-plan forget task that runs once after a backup.
// It applies the plan's retention policy scoped to snapshots tagged for that plan.
func NewOneoffForgetTask(repoProto *v1.Repo, planID string, flowID int64, at time.Time) Task {
	return &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeForget,
			TaskName:   fmt.Sprintf("forget for plan %q in repo %q", planID, repoProto.Id),
			TaskRepo:   repoProto,
			TaskPlanID: planID,
		},
		FlowID: flowID,
		RunAt:  at,
		ProtoOp: &v1.Operation{
			Op: &v1.Operation_OperationForget{},
		},
		Do: func(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
			if st.Op.GetOperationForget() == nil {
				panic("forget task with non-forget operation")
			}

			t := st.Task
			l := runner.Logger(ctx)

			plan, err := runner.GetPlan(t.PlanID())
			if err != nil {
				return NotifyError(ctx, runner, t.Name(), fmt.Errorf("get plan %q: %w", t.PlanID(), err), v1.Hook_CONDITION_FORGET_ERROR)
			}

			if protoutil.IsRetentionPolicyKeepAll(plan.Retention) {
				return forgetHelper(ctx, st, runner, plan.Retention)
			}

			tags := []string{repo.TagForPlan(t.PlanID())}
			if compat, err := UseLegacyCompatMode(l, runner, t.Repo().GetGuid(), t.PlanID()); err != nil {
				return NotifyError(ctx, runner, t.Name(), fmt.Errorf("check legacy compat mode: %w", err), v1.Hook_CONDITION_FORGET_ERROR)
			} else if !compat {
				tags = append(tags, repo.TagForInstance(runner.Config().Instance))
			} else {
				l.Warn("forgetting snapshots without instance ID, using legacy behavior (e.g. --tags not including instance ID)")
				l.Sugar().Warnf("to avoid this warning, tag all snapshots with the instance ID e.g. by running: \r\n"+
					"restic tag --set '%s' --set '%s' --tag '%s'", repo.TagForPlan(t.PlanID()), repo.TagForInstance(runner.Config().Instance), repo.TagForPlan(t.PlanID()))
			}

			return forgetHelper(ctx, st, runner, plan.Retention,
				repo.WithTags(tags...),
				repo.WithGroupBy(""),
			)
		},
	}
}

// ScheduledForgetTask is a repo-level forget task that runs on a schedule.
// It applies the repo's forget policy retention to all snapshots, grouped by tags.
type ScheduledForgetTask struct {
	BaseTask
	oneoffAt time.Time // when set, a single run at this time rather than the repo's policy.
}

// NewScheduledForgetTask returns the recurring forget for repo, which applies
// the repo's forget policy on the policy's schedule.
func NewScheduledForgetTask(repo *v1.Repo) Task {
	return &ScheduledForgetTask{BaseTask: scheduledForgetBase(repo)}
}

// NewOneoffRepoForgetTask returns a forget that applies the repo's forget
// policy once at `at`, regardless of the policy's schedule.
func NewOneoffRepoForgetTask(repo *v1.Repo, at time.Time) Task {
	return &ScheduledForgetTask{BaseTask: scheduledForgetBase(repo), oneoffAt: oneoffTime(at)}
}

func scheduledForgetBase(repo *v1.Repo) BaseTask {
	return BaseTask{
		TaskType:   TaskTypeScheduledForget,
		TaskName:   fmt.Sprintf("scheduled forget for repo %q", repo.Id),
		TaskRepo:   repo,
		TaskPlanID: PlanForSystemTasks,
	}
}

func (t *ScheduledForgetTask) Next(now time.Time, runner TaskRunner) (ScheduledTask, error) {
	if !t.oneoffAt.IsZero() {
		return ScheduledTask{
			RunAt: t.oneoffAt,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationForget{},
			},
		}, nil
	}

	repoProto, err := runner.GetRepo(t.RepoID())
	if err != nil {
		return ScheduledTask{}, fmt.Errorf("get repo %v: %w", t.RepoID(), err)
	}

	if repoProto.GetForgetPolicy().GetSchedule() == nil {
		return NeverScheduledTask, nil
	}

	var lastRan time.Time
	var foundBackup bool
	if err := runner.QueryOperations(oplog.Query{}.
		SetRepoGUID(repoProto.GetGuid()).
		SetReversed(true), func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING {
			return nil
		}
		if _, ok := op.Op.(*v1.Operation_OperationForget); ok && op.UnixTimeEndMs != 0 {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		if _, ok := op.Op.(*v1.Operation_OperationBackup); ok {
			foundBackup = true
		}
		return nil
	}); err != nil {
		return NeverScheduledTask, fmt.Errorf("finding last scheduled forget run time: %w", err)
	} else if !foundBackup {
		lastRan = now
	}

	runAt, err := protoutil.ResolveSchedule(repoProto.GetForgetPolicy().GetSchedule(), lastRan, now)
	if errors.Is(err, protoutil.ErrScheduleDisabled) {
		return NeverScheduledTask, nil
	} else if err != nil {
		return NeverScheduledTask, fmt.Errorf("resolve schedule: %w", err)
	}

	return ScheduledTask{
		RunAt: runAt,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationForget{},
		},
	}, nil
}

func (t *ScheduledForgetTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	repoProto, err := runner.GetRepo(t.RepoID())
	if err != nil {
		return NotifyError(ctx, runner, t.Name(), fmt.Errorf("get repo %q: %w", t.RepoID(), err), v1.Hook_CONDITION_FORGET_ERROR)
	}

	policy := repoProto.GetForgetPolicy().GetRetention()
	if err := forgetHelper(ctx, st, runner, policy,
		repo.WithGroupBy("tags"),
	); err != nil {
		return err
	}

	if protoutil.IsRetentionPolicyKeepAll(policy) {
		return nil
	}

	// Schedule a stats task after successful forget
	if e := runner.ScheduleTask(NewStatsTask(t.Repo()), TaskPriorityStats); e != nil {
		zap.L().Error("schedule stats task", zap.Error(e))
	}

	return nil
}

// forgetHelper contains the shared logic for running a forget operation.
// It handles unlock, hooks, calling forget, and marking forgotten snapshots in the oplog.
func forgetHelper(ctx context.Context, st ScheduledTask, runner TaskRunner, policy *v1.RetentionPolicy, opts ...repo.Option) error {
	t := st.Task

	if protoutil.IsRetentionPolicyKeepAll(policy) {
		if st.Op != nil {
			st.Op.Op = &v1.Operation_OperationForget{
				OperationForget: &v1.OperationForget{
					Policy: policy,
				},
			}
		}
		runner.Logger(ctx).Debug("skipping forget, retention policy is keep-all")
		return nil
	}

	notifyError := func(err error) error {
		return NotifyError(ctx, runner, t.Name(), err, v1.Hook_CONDITION_FORGET_ERROR)
	}

	r, err := runner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return notifyError(fmt.Errorf("get repo %q: %w", t.RepoID(), err))
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{
		v1.Hook_CONDITION_FORGET_START,
	}, HookVars{}); err != nil {
		return notifyError(fmt.Errorf("forget start hook: %w", err))
	}

	if err := r.UnlockIfAutoEnabled(ctx); err != nil {
		return notifyError(fmt.Errorf("auto unlock repo %q: %w", t.RepoID(), err))
	}

	forgot, err := r.Forget(ctx, policy, opts...)

	forgetOp := &v1.Operation_OperationForget{
		OperationForget: &v1.OperationForget{
			Forget: forgot,
			Policy: policy,
		},
	}
	if st.Op != nil {
		st.Op.Op = forgetOp
	}

	// Mark forgotten snapshots in the oplog
	var ops []*v1.Operation
	for _, f := range forgot {
		if e := runner.QueryOperations(oplog.Query{}.
			SetRepoGUID(t.Repo().GetGuid()).
			SetSnapshotID(f.Id), func(op *v1.Operation) error {
			ops = append(ops, op)
			return nil
		}); e != nil {
			err = multierror.Append(err, fmt.Errorf("lookup snapshot %v: %w", f.Id, e))
		}
	}

	l := runner.Logger(ctx)
	l.Sugar().Debugf("found %v snapshots were forgotten, marking this in oplog", len(ops))

	for _, op := range ops {
		if indexOp, ok := op.Op.(*v1.Operation_OperationIndexSnapshot); ok && !indexOp.OperationIndexSnapshot.GetForgot() {
			if indexOp.OperationIndexSnapshot == nil {
				indexOp.OperationIndexSnapshot = &v1.OperationIndexSnapshot{}
			}
			indexOp.OperationIndexSnapshot.Forgot = true
			if e := runner.UpdateOperation(op); e != nil {
				err = multierror.Append(err, fmt.Errorf("mark index snapshot %v as forgotten: %w", op.Id, e))
			}
		}
	}

	if err != nil {
		return notifyError(fmt.Errorf("forget: %w", err))
	}

	if e := runner.ExecuteHooks(ctx, []v1.Hook_Condition{
		v1.Hook_CONDITION_FORGET_SUCCESS,
	}, HookVars{}); e != nil {
		return PostCompletionHookError(l, "forget end hook", e)
	}

	return nil
}

// UseLegacyCompatMode checks if there are any snapshots that were created without a `created-by` tag still exist in the repo.
// The property is overridden if mixed `created-by` tag values are found.
func UseLegacyCompatMode(l *zap.Logger, taskRunner TaskRunner, repoGUID, planID string) (bool, error) {
	instanceIDs := make(map[string]struct{})
	if err := taskRunner.QueryOperations(oplog.Query{}.SetRepoGUID(repoGUID).SetPlanID(planID).SetReversed(true), func(op *v1.Operation) error {
		if snapshotOp, ok := op.Op.(*v1.Operation_OperationIndexSnapshot); ok && !snapshotOp.OperationIndexSnapshot.GetForgot() {
			tags := snapshotOp.OperationIndexSnapshot.GetSnapshot().GetTags()
			instanceIDs[repo.InstanceIDFromTags(tags)] = struct{}{}
		}
		return nil
	}); err != nil {
		return false, err
	}
	if _, ok := instanceIDs[""]; !ok {
		return false, nil
	}
	delete(instanceIDs, "")
	if len(instanceIDs) > 1 {
		l.Sugar().Warn("found mixed instance IDs in indexed snapshots, overriding legacy forget behavior to include instance ID tags. This may result in unexpected behavior -- please inspect the tags on your snapshots.")
		return false, nil
	}
	l.Sugar().Warn("found legacy snapshots without instance ID, recommending legacy forget behavior.")
	return true, nil
}
