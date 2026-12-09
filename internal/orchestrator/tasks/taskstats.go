package tasks

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
)

type StatsTask struct {
	BaseTask
	oneoffAt time.Time // when set, a single run at this time rather than at most daily.
}

// NewStatsTask returns a stats task for repo that runs unless stats were
// collected within the last day.
func NewStatsTask(repo *v1.Repo) Task {
	return &StatsTask{BaseTask: statsBase(repo)}
}

// NewOneoffStatsTask returns a stats task that runs once at `at`.
func NewOneoffStatsTask(repo *v1.Repo, at time.Time) Task {
	return &StatsTask{BaseTask: statsBase(repo), oneoffAt: oneoffTime(at)}
}

func statsBase(repo *v1.Repo) BaseTask {
	return BaseTask{
		TaskType:   TaskTypeStats,
		TaskName:   fmt.Sprintf("stats for repo %q", repo.Id),
		TaskRepo:   repo,
		TaskPlanID: PlanForSystemTasks,
	}
}

func (t *StatsTask) Next(now time.Time, runner TaskRunner) (ScheduledTask, error) {
	if !t.oneoffAt.IsZero() {
		return ScheduledTask{
			RunAt: t.oneoffAt,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationStats{},
			},
		}, nil
	}

	// check last stats time
	var lastRan time.Time
	if err := runner.QueryOperations(oplog.Query{}.
		SetInstanceID(runner.InstanceID()). // note: this means that stats tasks run by remote instances are ignored.
		SetRepoGUID(t.Repo().GetGuid()).
		SetReversed(true), func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			return nil
		}
		if _, ok := op.Op.(*v1.Operation_OperationStats); ok && op.UnixTimeEndMs != 0 {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		return nil
	}); err != nil {
		return NeverScheduledTask, fmt.Errorf("finding last check run time: %w", err)
	}

	// Runs at most once per day.
	if time.Since(lastRan) < 24*time.Hour {
		return NeverScheduledTask, nil
	}
	return ScheduledTask{
		RunAt: now,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationStats{},
		},
	}, nil
}

func (t *StatsTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	if err := NotifyError(ctx, runner, st.Task.Name(), statsHelper(ctx, st, runner)); err != nil {
		return err
	}

	return nil
}

func statsHelper(ctx context.Context, st ScheduledTask, taskRunner TaskRunner) error {
	t := st.Task

	repo, err := taskRunner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return fmt.Errorf("get repo %q: %w", t.RepoID(), err)
	}

	stats, err := repo.Stats(ctx)
	if err != nil {
		return fmt.Errorf("get stats: %w", err)
	}

	metric.GetRegistry().RecordRepoStats(t.RepoID(), stats.GetTotalSize(), stats.GetTotalUncompressedSize(), stats.GetSnapshotCount())

	op := st.Op
	op.Op = &v1.Operation_OperationStats{
		OperationStats: &v1.OperationStats{
			Stats: stats,
		},
	}

	return nil
}
