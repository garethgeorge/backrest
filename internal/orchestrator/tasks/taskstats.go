package tasks

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
)

type StatsTask struct {
	BaseTask
}

type RateLimitedStatsTask struct {
	*StatsTask
	ran atomic.Bool
}

var (
	_ Task          = &StatsTask{}
	_ RecurringTask = &RateLimitedStatsTask{}
)

func NewOneoffStatsTask(repo *v1.Repo, planID string) Task {
	return &StatsTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeStats,
			TaskName:   fmt.Sprintf("stats for repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: planID,
		},
	}
}

func NewRateLimitedStatsTask(repo *v1.Repo, planID string) RecurringTask {
	return &RateLimitedStatsTask{
		StatsTask: &StatsTask{
			BaseTask: BaseTask{
				TaskType:   TaskTypeStats,
				TaskName:   fmt.Sprintf("stats for repo %q", repo.Id),
				TaskRepo:   repo,
				TaskPlanID: planID,
			},
		},
	}
}

func (t *StatsTask) NewOperation() *v1.Operation {
	return &v1.Operation{
		Op: &v1.Operation_OperationStats{},
	}
}

func (t *RateLimitedStatsTask) NextRun(now time.Time, sc ScheduleContext) (time.Time, error) {
	if t.ran.Load() {
		return time.Time{}, nil
	}

	lastRan, err := findLastCompletedOpTime(sc, oplog.Query{}.
		SetInstanceID(sc.InstanceID()). // note: this means that stats tasks run by remote instances are ignored.
		SetRepoGUID(t.Repo().GetGuid()),
		func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationStats); return ok },
	)
	if err != nil {
		return time.Time{}, fmt.Errorf("finding last stats run time: %w", err)
	}

	// Runs at most once per day.
	if !lastRan.IsZero() && now.Sub(lastRan) < 24*time.Hour {
		return time.Time{}, nil
	}
	return now, nil
}

func (t *RateLimitedStatsTask) Run(ctx context.Context, op *v1.Operation, runner TaskRunner) error {
	defer t.ran.Store(true)
	return t.StatsTask.Run(ctx, op, runner)
}

func (t *StatsTask) Run(ctx context.Context, op *v1.Operation, runner TaskRunner) error {
	if err := NotifyError(ctx, runner, t.Name(), statsHelper(ctx, t, op, runner)); err != nil {
		return err
	}
	return nil
}

func statsHelper(ctx context.Context, t Task, op *v1.Operation, taskRunner TaskRunner) error {
	repo, err := taskRunner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return fmt.Errorf("get repo %q: %w", t.RepoID(), err)
	}

	stats, err := repo.Stats(ctx)
	if err != nil {
		return fmt.Errorf("get stats: %w", err)
	}

	metric.GetRegistry().RecordRepoStats(t.RepoID(), stats.GetTotalSize(), stats.GetTotalUncompressedSize(), stats.GetSnapshotCount())

	op.Op = &v1.Operation_OperationStats{
		OperationStats: &v1.OperationStats{
			Stats: stats,
		},
	}

	return nil
}
