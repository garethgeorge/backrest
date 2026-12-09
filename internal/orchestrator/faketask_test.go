package orchestrator

import (
	"context"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

// fakeTask is a task whose scheduling and behaviour are set by the test. By
// default it runs every interval and does nothing.
type fakeTask struct {
	tasks.BaseTask
	interval time.Duration
	// withOp gives each run an operation, recorded in the oplog.
	withOp bool
	// next, if set, overrides interval: it returns the run time after now, or
	// nil for no further run.
	next func(now time.Time) *time.Time
	// run, if set, is the task's work.
	run func() error

	mu        sync.Mutex
	never     bool // Next reports no run while set.
	everNever bool // never has been set at some point.
	asked     int  // number of Next calls.
}

var _ tasks.Task = &fakeTask{}

func newFakeTask(taskType, repoID, planID string, interval time.Duration) *fakeTask {
	t := &fakeTask{
		BaseTask: tasks.BaseTask{TaskType: taskType, TaskName: taskType + " " + repoID + " " + planID, TaskPlanID: planID},
		interval: interval,
		withOp:   repoID != "", // operations belong to a repo.
	}
	if repoID != "" {
		t.TaskRepo = &v1.Repo{Id: repoID, Guid: "guid-" + repoID}
	}
	return t
}

// newFakeFuncTask returns a fakeTask with no repo, plan or operation whose
// scheduling and work are the given functions.
func newFakeFuncTask(run func() error, next func(now time.Time) *time.Time) *fakeTask {
	return &fakeTask{BaseTask: tasks.BaseTask{TaskType: "fake", TaskName: "fake task"}, run: run, next: next}
}

func (t *fakeTask) setNever(never bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.never = never
	t.everNever = t.everNever || never
}

func (t *fakeTask) nextCalls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.asked
}

func (t *fakeTask) Next(now time.Time, _ tasks.TaskRunner) (tasks.ScheduledTask, error) {
	t.mu.Lock()
	t.asked++
	never := t.never
	t.mu.Unlock()
	if never {
		return tasks.NeverScheduledTask, nil
	}
	at := now.Add(t.interval)
	if t.next != nil {
		next := t.next(now)
		if next == nil {
			return tasks.NeverScheduledTask, nil
		}
		at = *next
	}
	st := tasks.ScheduledTask{Task: t, RunAt: at}
	if t.withOp {
		st.Op = &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}
	}
	return st, nil
}

func (t *fakeTask) Run(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
	if t.run != nil {
		return t.run()
	}
	return nil
}
