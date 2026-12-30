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
	force  bool
	didRun bool
}

func NewStatsTask(repo *v1.Repo, planID string, force bool) Task {
	return &StatsTask{
		BaseTask: BaseTask{
			TaskType:     TaskTypeStats,
			TaskName:     fmt.Sprintf("stats for repo %q", repo.Id),
			TaskRepo:     repo,
			TaskPlanID:   planID,
			PlanOptional: true,
			TaskScope:    v1.Hook_SCOPE_TASK,
		},
		force: force,
	}
}

func (t *StatsTask) Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error) {
	if t.didRun {
		return NeverScheduledTask, nil
	}

	if t.force {
		t.didRun = true
		return ScheduledTask{
			RunAt: now,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationStats{},
			},
		}, nil
	}

	// check last stats time
	lastRan, err := findLastCompletedOpTime(sctx, oplog.Query{}.
		SetInstanceID(sctx.InstanceID()). // note: this means that stats tasks run by remote instances are ignored.
		SetRepoGUID(t.Repo().GetGuid()),
		func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationStats); return ok },
	)
	if err != nil {
		return NeverScheduledTask, fmt.Errorf("finding last stats run time: %w", err)
	}
	t.didRun = true

	// Runs at most once per day.
	if !lastRan.IsZero() && now.Sub(lastRan) < 24*time.Hour {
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
	if err := runner.AssertInScope(v1.Hook_SCOPE_TASK); err != nil {
		return err
	}
	return statsHelper(ctx, st, runner)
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
