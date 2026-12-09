package orchestrator

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

// schedulerHarness runs a scheduler against an in-memory oplog and a fake
// clock, with tests standing in for the executor.
type schedulerHarness struct {
	*scheduler
	log   *oplog.OpLog
	clock *fakeClock

	targetsMu sync.Mutex
	gone      map[string]bool // plan IDs whose target no longer exists.
}

func newSchedulerHarness(t testing.TB) *schedulerHarness {
	h := &schedulerHarness{
		log:   newTestOpLog(t),
		clock: newFakeClock(time.Unix(1_000_000, 0)),
		gone:  map[string]bool{},
	}
	newRun := func(task tasks.Task, at time.Time) (tasks.ScheduledTask, error) {
		st, err := task.Next(at, nil)
		if err != nil || st.Eq(tasks.NeverScheduledTask) {
			return st, err
		}
		st.Task = task
		if st.Op != nil {
			st.Op.InstanceId, st.Op.RepoId, st.Op.RepoGuid, st.Op.PlanId = "instance1", task.RepoID(), "guid1", task.PlanID()
			st.Op.Status = v1.OperationStatus_STATUS_PENDING
			st.Op.UnixTimeStartMs = st.RunAt.UnixMilli()
			if err := h.log.Add(st.Op); err != nil {
				return tasks.NeverScheduledTask, err
			}
		}
		return st, nil
	}
	h.scheduler = newScheduler(newRun, oplogRecorder{log: h.log, now: h.clock.Now}, h.clock.Now, h.validTarget)
	return h
}

func (h *schedulerHarness) validTarget(t tasks.Task) error {
	h.targetsMu.Lock()
	defer h.targetsMu.Unlock()
	if h.gone[t.PlanID()] {
		return fmt.Errorf("%w: %q", ErrPlanNotFound, t.PlanID())
	}
	return nil
}

// setTargetGone makes tasks for planID fail the target check.
func (h *schedulerHarness) setTargetGone(planID string, gone bool) {
	h.targetsMu.Lock()
	defer h.targetsMu.Unlock()
	h.gone[planID] = gone
}

func (h *schedulerHarness) mustSetJobs(t testing.TB, defs ...jobDef) {
	t.Helper()
	if err := h.setJobs(defs); err != nil {
		t.Fatalf("setJobs: %v", err)
	}
}

func (h *schedulerHarness) queued() []run { return h.queue.GetAll() }

// take removes the only queued run, as if dequeued to execute.
func (h *schedulerHarness) take(t testing.TB) run {
	t.Helper()
	runs := h.queued()
	if len(runs) != 1 {
		t.Fatalf("want exactly 1 queued run to take, got %d", len(runs))
	}
	h.queue.Remove(runs[0])
	return runs[0]
}

// finish records r's result on its operation as the executor does, then
// reports it to the scheduler. It returns whether r is retried.
func (h *schedulerHarness) finish(t testing.TB, r *run, err error) bool {
	if r.Op != nil {
		var retryErr *tasks.TaskRetryError
		switch {
		case err == nil:
			r.Op.Status = v1.OperationStatus_STATUS_SUCCESS
		case errors.As(err, &retryErr):
			r.Op.Status = v1.OperationStatus_STATUS_PENDING
		default:
			r.Op.Status = v1.OperationStatus_STATUS_ERROR
		}
		if err != nil {
			r.Op.DisplayMessage = err.Error()
		}
		r.Op.UnixTimeEndMs = h.clock.Now().UnixMilli()
		if e := h.log.Update(r.Op); e != nil {
			t.Errorf("record result: %v", e)
		}
	}
	return h.done(r, err)
}

func (h *schedulerHarness) op(t testing.TB, id int64) *v1.Operation {
	t.Helper()
	op, err := h.log.Get(id)
	if err != nil {
		t.Fatalf("get op %d: %v", id, err)
	}
	return op
}

// checkInvariants checks what must hold between operations, given the runs
// the test is currently executing:
//   - a job never has more than one run in flight, and has exactly one while
//     running unless its task has reported no next run;
//   - a job's current run is the one in flight, and stale runs are never queued;
//   - nothing is queued while stopped;
//   - no operation is left pending without a queued or executing run.
func (h *schedulerHarness) checkInvariants(t testing.TB, executing []run) {
	t.Helper()
	h.mu.Lock()
	inFlight := map[*job]int{}
	live := map[int64]bool{}
	for _, r := range h.queue.GetAll() {
		live[r.Op.GetId()] = true
		if r.job == nil {
			continue
		}
		if h.liveJobLocked(&r) == nil {
			h.mu.Unlock()
			t.Fatalf("stale run of %v is queued", r.job.def.key)
		}
		inFlight[r.job]++
	}
	for i := range executing {
		live[executing[i].Op.GetId()] = true
		if j := h.liveJobLocked(&executing[i]); j != nil {
			inFlight[j]++
		}
	}
	var problems []string
	for _, j := range h.jobs {
		ft := j.def.task.(*fakeTask)
		ft.mu.Lock()
		mayBeIdle := h.stopped || ft.everNever
		ft.mu.Unlock()
		if n := inFlight[j]; n > 1 || (n == 0 && !mayBeIdle) {
			problems = append(problems, fmt.Sprintf("job %v has %d runs in flight", j.def.key, n))
		}
		if (j.current != 0) != (inFlight[j] == 1) {
			problems = append(problems, fmt.Sprintf("job %v: current=%d but %d runs in flight", j.def.key, j.current, inFlight[j]))
		}
	}
	stopped := h.stopped
	h.mu.Unlock()
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "; "))
	}

	if stopped && len(h.queued()) != 0 {
		t.Fatalf("%d runs queued while stopped", len(h.queued()))
	}
	if err := h.log.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING && !live[op.Id] {
			return fmt.Errorf("op %d is pending but has no queued or executing run", op.Id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func backupJob(task *fakeTask) jobDef {
	return jobDef{key: planJobKey(task.Type(), task.PlanID()), task: task, priority: tasks.TaskPriorityDefault}
}

func repoJob(task *fakeTask) jobDef {
	return jobDef{key: repoJobKey(task.Type(), task.RepoID()), task: task, priority: tasks.TaskPriorityPrune}
}

func newBackupTask(planID string, interval time.Duration) *fakeTask {
	return newFakeTask(tasks.TaskTypeBackup, "repo1", planID, interval)
}

func newOneoffTask(planID string) *fakeTask {
	return newFakeTask(tasks.TaskTypeRestore, "repo1", planID, 0)
}

var (
	errFailed  = errors.New("boom")
	retryLater = &tasks.TaskRetryError{Err: errors.New("transient"), Backoff: func(int) time.Duration { return time.Minute }}
)

func TestSchedulerJobKeepsOneRunInFlight(t *testing.T) {
	jobs := map[string]jobDef{
		"plan backup": backupJob(newBackupTask("plan1", time.Hour)),
		"repo prune":  repoJob(newFakeTask(tasks.TaskTypePrune, "repo1", tasks.PlanForSystemTasks, time.Hour)),
		"system job":  {key: jobKey{taskType: tasks.TaskTypeCollectGarbage}, task: newFakeTask(tasks.TaskTypeCollectGarbage, "", "", time.Hour)},
	}
	results := map[string]error{"success": nil, "failure": errFailed, "cancelled": tasks.TaskCancelledError{}}
	for jobName, def := range jobs {
		for resultName, result := range results {
			t.Run(jobName+"/"+resultName, func(t *testing.T) {
				h := newSchedulerHarness(t)
				h.mustSetJobs(t, def)
				running := h.take(t)

				for i := 0; i < 3; i++ {
					h.mustSetJobs(t, def) // e.g. config changes and clock jumps.
					if got := len(h.queued()); got != 0 {
						t.Fatalf("reset %d queued a second run while one executes: %d", i, got)
					}
				}
				h.clock.Advance(5 * time.Minute)
				if h.finish(t, &running, result) {
					t.Fatal("unexpected retry")
				}
				runs := h.queued()
				if want := h.clock.Now().Add(time.Hour); len(runs) != 1 || !runs[0].RunAt.Equal(want) {
					t.Fatalf("want one next run at %v, got %v", want, runs)
				}
			})
		}
	}
}

func TestSchedulerJobNextRunUsesCurrentDefinition(t *testing.T) {
	h := newSchedulerHarness(t)
	h.mustSetJobs(t, backupJob(newBackupTask("plan1", time.Hour)))
	running := h.take(t)

	// Same job (same plan), new definition while the old run executes.
	h.mustSetJobs(t, backupJob(newBackupTask("plan1", 24*time.Hour)))
	h.finish(t, &running, nil)
	runs := h.queued()
	if want := h.clock.Now().Add(24 * time.Hour); len(runs) != 1 || !runs[0].RunAt.Equal(want) {
		t.Fatalf("want one run at %v from the new definition, got %v", want, runs)
	}
}

func TestSchedulerJobsAndOneoffsAreIndependent(t *testing.T) {
	h := newSchedulerHarness(t)
	plan1, plan2 := backupJob(newBackupTask("plan1", time.Hour)), backupJob(newBackupTask("plan2", time.Hour))
	h.mustSetJobs(t, plan1, plan2)
	oneoffID, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive)
	if err != nil {
		t.Fatal(err)
	}
	var running run
	for _, r := range h.queued() {
		if r.job != nil && r.job.def.key == plan1.key {
			running = r
		}
	}
	h.queue.Remove(running)

	count := func() (p1, p2, oneoffs int) {
		for _, r := range h.queued() {
			switch {
			case r.job == nil && r.Op.GetId() == oneoffID:
				oneoffs++
			case r.job != nil && r.job.def.key == plan1.key:
				p1++
			case r.job != nil && r.job.def.key == plan2.key:
				p2++
			}
		}
		return
	}
	h.mustSetJobs(t, plan1, plan2)
	if p1, p2, oneoffs := count(); p1 != 0 || p2 != 1 || oneoffs != 1 {
		t.Fatalf("after reset: plan1=%d plan2=%d oneoffs=%d, want 0/1/1", p1, p2, oneoffs)
	}
	h.finish(t, &running, nil)
	if p1, p2, oneoffs := count(); p1 != 1 || p2 != 1 || oneoffs != 1 {
		t.Fatalf("after completion: plan1=%d plan2=%d oneoffs=%d, want 1/1/1", p1, p2, oneoffs)
	}
}

func TestSchedulerRemovedJobRunIsStale(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"success", nil}, {"failure", errFailed}, {"retry", retryLater}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSchedulerHarness(t)
			h.mustSetJobs(t, backupJob(newBackupTask("plan1", time.Hour)))
			running := h.take(t)
			h.mustSetJobs(t)
			h.mu.Lock()
			kept := len(h.jobs)
			h.mu.Unlock()
			if kept != 0 {
				t.Fatalf("removed job kept: %d jobs", kept)
			}
			if h.finish(t, &running, tc.err) {
				t.Fatal("stale run was retried")
			}
			if got := len(h.queued()); got != 0 {
				t.Fatalf("stale run scheduled %d runs", got)
			}
			h.checkInvariants(t, nil)
		})
	}
}

func TestSchedulerRecreatedJobIgnoresOldRun(t *testing.T) {
	h := newSchedulerHarness(t)
	def := backupJob(newBackupTask("plan1", time.Hour))
	h.mustSetJobs(t, def)
	old := h.take(t)
	h.mustSetJobs(t)      // plan removed...
	h.mustSetJobs(t, def) // ...and added back: a new job schedules at once.
	if got := len(h.queued()); got != 1 {
		t.Fatalf("re-added job: want 1 queued run, got %d", got)
	}
	h.finish(t, &old, nil)
	if got := len(h.queued()); got != 1 {
		t.Fatalf("old run's completion added a run: %d queued", got)
	}
}

func TestSchedulerRetryRequiresValidTarget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		oneoff    bool
		gone      bool
		wantRetry bool
	}{
		{"oneoff valid", true, false, true},
		{"oneoff target gone", true, true, false},
		{"job valid", false, false, true},
		{"job target gone", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSchedulerHarness(t)
			if tc.oneoff {
				if _, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive); err != nil {
					t.Fatal(err)
				}
			} else {
				h.mustSetJobs(t, backupJob(newBackupTask("plan1", time.Hour)))
			}
			running := h.take(t)
			h.setTargetGone("plan1", tc.gone)

			if got := h.finish(t, &running, retryLater); got != tc.wantRetry {
				t.Fatalf("retried = %v, want %v", got, tc.wantRetry)
			}
			runs := h.queued()
			switch {
			case tc.wantRetry:
				if len(runs) != 1 || runs[0].Op.GetId() != running.Op.GetId() {
					t.Fatalf("want the same run requeued, got %v", runs)
				}
			case tc.oneoff:
				if len(runs) != 0 {
					t.Fatalf("one-off that can't retry must finish, got %d queued", len(runs))
				}
			default:
				if len(runs) != 1 || runs[0].Op.GetId() == running.Op.GetId() {
					t.Fatalf("job that can't retry must schedule a fresh run, got %v", runs)
				}
			}
		})
	}
}

func TestSchedulerRetryRestoresOperation(t *testing.T) {
	h := newSchedulerHarness(t)
	h.mustSetJobs(t, backupJob(newBackupTask("plan1", time.Hour)))
	running := h.take(t)
	pristine := h.op(t, running.Op.GetId())

	h.clock.Advance(time.Minute)
	if !h.finish(t, &running, retryLater) {
		t.Fatal("expected retry")
	}
	retry := h.queued()[0]
	if want := h.clock.Now().Add(time.Minute); !retry.RunAt.Equal(want) {
		t.Fatalf("retry at %v, want %v after the backoff", retry.RunAt, want)
	}
	stored := h.op(t, retry.Op.GetId())
	if stored.GetStatus() != pristine.GetStatus() || stored.GetUnixTimeEndMs() != 0 {
		t.Fatalf("retry kept the failed attempt's state: status=%v end=%d", stored.GetStatus(), stored.GetUnixTimeEndMs())
	}
	if stored.GetUnixTimeStartMs() != retry.RunAt.UnixMilli() || !strings.Contains(stored.GetDisplayMessage(), "waiting for retry") {
		t.Fatalf("retry op: start=%d (want %d) message=%q", stored.GetUnixTimeStartMs(), retry.RunAt.UnixMilli(), stored.GetDisplayMessage())
	}
	if retry.retryCount != 1 {
		t.Fatalf("retryCount = %d, want 1", retry.retryCount)
	}
}

func TestSchedulerOneoffNeverRescheduled(t *testing.T) {
	h := newSchedulerHarness(t)
	task := newOneoffTask("plan1") // would run again if asked.
	if _, err := h.submit(task, tasks.TaskPriorityInteractive); err != nil {
		t.Fatal(err)
	}
	running := h.take(t)
	h.finish(t, &running, errFailed)
	if got := len(h.queued()); got != 0 || task.nextCalls() != 1 {
		t.Fatalf("one-off was rescheduled: %d queued, Next asked %d times", got, task.nextCalls())
	}
}

func TestSchedulerCallbacks(t *testing.T) {
	h := newSchedulerHarness(t)
	got := make(chan error, 3)
	if _, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive, func(err error) { got <- err }); err != nil {
		t.Fatal(err)
	}
	running := h.take(t)
	if !h.finish(t, &running, retryLater) {
		t.Fatal("expected retry")
	}
	select {
	case err := <-got:
		t.Fatalf("callback fired on retry: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	running = h.take(t)
	h.finish(t, &running, errFailed)
	select {
	case err := <-got:
		if !errors.Is(err, errFailed) {
			t.Fatalf("callback err = %v, want the run's error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("callback did not fire when the one-off finished")
	}
}

func TestSchedulerCancelQueuedRun(t *testing.T) {
	h := newSchedulerHarness(t)
	h.mustSetJobs(t, backupJob(newBackupTask("plan1", time.Hour)))
	cbErr := make(chan error, 1)
	oneoffID, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive, func(err error) { cbErr <- err })
	if err != nil {
		t.Fatal(err)
	}
	var jobRun run
	for _, r := range h.queued() {
		if r.job != nil {
			jobRun = r
		}
	}

	for _, id := range []int64{oneoffID, jobRun.Op.GetId()} {
		if found, err := h.cancel(id, v1.OperationStatus_STATUS_USER_CANCELLED); !found || err != nil {
			t.Fatalf("cancel %d: found=%v err=%v", id, found, err)
		}
		if got := h.op(t, id).GetStatus(); got != v1.OperationStatus_STATUS_USER_CANCELLED {
			t.Fatalf("cancelled op %d status = %v", id, got)
		}
	}
	select {
	case err := <-cbErr:
		if !errors.Is(err, tasks.TaskCancelledError{}) {
			t.Fatalf("cancelled one-off's callback err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled one-off's callback did not fire")
	}
	// The job's run after the cancelled one, not a run computed from now.
	runs := h.queued()
	if want := jobRun.RunAt.Add(time.Hour); len(runs) != 1 || runs[0].job == nil || !runs[0].RunAt.Equal(want) {
		t.Fatalf("want only the job's next run, at %v; got %v", want, runs)
	}
	if found, _ := h.cancel(9999, v1.OperationStatus_STATUS_USER_CANCELLED); found {
		t.Fatal("cancel of unknown op reported found")
	}
	h.checkInvariants(t, nil)
}

func TestSchedulerRescheduleJob(t *testing.T) {
	h := newSchedulerHarness(t)
	def := backupJob(newBackupTask("plan1", time.Hour))
	h.mustSetJobs(t, def)
	before := h.queued()[0].Op.GetId()

	// Queued: replaced by a fresh run.
	if err := h.rescheduleJob(def.key, "test"); err != nil {
		t.Fatal(err)
	}
	runs := h.queued()
	if len(runs) != 1 || runs[0].Op.GetId() == before {
		t.Fatalf("queued run was not replaced: %v", runs)
	}

	// Executing: nothing changes until it completes.
	running := h.take(t)
	if err := h.rescheduleJob(def.key, "test"); err != nil {
		t.Fatal(err)
	}
	if got := len(h.queued()); got != 0 {
		t.Fatalf("rescheduleJob queued a run while one executes: %d", got)
	}
	h.finish(t, &running, nil)
	if got := len(h.queued()); got != 1 {
		t.Fatalf("want 1 run after completion, got %d", got)
	}

	// Unknown job: no-op.
	if err := h.rescheduleJob(planJobKey(tasks.TaskTypeBackup, "nope"), "test"); err != nil {
		t.Fatal(err)
	}
	h.checkInvariants(t, nil)
}

// A job whose next run is "never" (e.g. a plan with no schedule) must not be
// left looking as if a run were in flight, or it would never be scheduled
// again once it gets a schedule.
func TestSchedulerJobWithNoNextRunCanBeScheduledLater(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, h *schedulerHarness, r run)
	}{
		{"done", func(t *testing.T, h *schedulerHarness, r run) { h.finish(t, &r, nil) }},
		{"cancel", func(t *testing.T, h *schedulerHarness, r run) {
			h.queue.Enqueue(r.RunAt, r.priority, r) // put it back so cancel finds it queued.
			if found, err := h.cancel(r.Op.GetId(), v1.OperationStatus_STATUS_USER_CANCELLED); !found || err != nil {
				t.Fatalf("cancel: found=%v err=%v", found, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSchedulerHarness(t)
			task := newBackupTask("plan1", time.Hour)
			def := backupJob(task)
			h.mustSetJobs(t, def)
			r := h.take(t)
			task.setNever(true)
			tc.end(t, h, r)
			if got := len(h.queued()); got != 0 {
				t.Fatalf("job with no next run queued %d runs", got)
			}

			task.setNever(false)
			h.mustSetJobs(t, def)
			if got := len(h.queued()); got != 1 {
				t.Fatalf("job that regained a schedule: want 1 queued run, got %d", got)
			}
		})
	}
}

func TestSchedulerShutdownAndRestart(t *testing.T) {
	h := newSchedulerHarness(t)
	idle, busy := backupJob(newBackupTask("plan1", time.Hour)), backupJob(newBackupTask("plan2", time.Hour))
	h.mustSetJobs(t, idle, busy)
	var running run
	for _, r := range h.queued() {
		if r.job.def.key == busy.key {
			running = r
		}
	}
	h.queue.Remove(running)
	cb := make(chan error, 1)
	if _, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive, func(err error) { cb <- err }); err != nil {
		t.Fatal(err)
	}

	h.shutdown(nil)
	if got := len(h.queued()); got != 0 {
		t.Fatalf("shutdown left %d queued", got)
	}
	select {
	case err := <-cb:
		if !errors.Is(err, ErrOrchestratorStopped) {
			t.Fatalf("discarded one-off's callback err = %v, want ErrOrchestratorStopped", err)
		}
	case <-time.After(time.Second):
		t.Fatal("discarded one-off's callback did not fire")
	}

	// While stopped: runs finish without follow-ups, and config changes are
	// remembered but nothing is queued.
	if h.finish(t, &running, retryLater) {
		t.Fatal("retried after shutdown")
	}
	plan3 := backupJob(newBackupTask("plan3", time.Hour))
	h.mustSetJobs(t, idle, busy, plan3)
	if got := len(h.queued()); got != 0 {
		t.Fatalf("scheduled while stopped: %d queued", got)
	}
	if _, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive); !errors.Is(err, ErrOrchestratorStopped) {
		t.Fatalf("submit after shutdown err = %v, want ErrOrchestratorStopped", err)
	}
	h.checkInvariants(t, nil)

	// Restart: every job gets a run.
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	if got := len(h.queued()); got != 3 {
		t.Fatalf("after restart: want 3 queued runs, got %d", got)
	}
	h.checkInvariants(t, nil)
}

// Discarded job runs that never ran are placeholders and are deleted; any
// other discarded run's operation is kept, marked cancelled.
func TestSchedulerDiscardedOperations(t *testing.T) {
	h := newSchedulerHarness(t)
	def := backupJob(newBackupTask("plan1", time.Hour))
	retried := backupJob(newBackupTask("plan2", time.Hour))
	h.mustSetJobs(t, def, retried)
	var placeholderID int64
	for _, r := range h.queued() {
		if r.job.def.key == retried.key {
			h.queue.Remove(r)
			if !h.finish(t, &r, retryLater) {
				t.Fatal("expected retry")
			}
		} else {
			placeholderID = r.Op.GetId()
		}
	}
	var retryID int64
	for _, r := range h.queued() {
		if r.retryCount > 0 {
			retryID = r.Op.GetId()
		}
	}
	oneoffID, err := h.submit(newOneoffTask("plan1"), tasks.TaskPriorityInteractive)
	if err != nil {
		t.Fatal(err)
	}

	h.setTargetGone("plan1", true) // the one-off's target disappears.
	h.mustSetJobs(t, def, retried)

	if _, err := h.log.Get(placeholderID); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("discarded placeholder: want deleted, got err=%v", err)
	}
	for name, id := range map[string]int64{"retry": retryID, "one-off": oneoffID} {
		if got := h.op(t, id).GetStatus(); got != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			t.Fatalf("discarded %s op status = %v, want SYSTEM_CANCELLED", name, got)
		}
	}
	h.checkInvariants(t, nil)
}

// A retry the scheduler declines must not leave the attempt's operation pending.
func TestSchedulerAbandonedRetryFinalizesOperation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		block    func(t *testing.T, h *schedulerHarness)
		inReason string
	}{
		{"job removed", func(t *testing.T, h *schedulerHarness) { h.mustSetJobs(t) }, "removed or replaced"},
		{"target gone", func(t *testing.T, h *schedulerHarness) { h.setTargetGone("plan1", true) }, ErrPlanNotFound.Error()},
		{"shutdown", func(t *testing.T, h *schedulerHarness) { h.shutdown(nil) }, "shutdown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSchedulerHarness(t)
			h.mustSetJobs(t, backupJob(newBackupTask("plan1", time.Hour)))
			running := h.take(t)
			tc.block(t, h)
			if h.finish(t, &running, retryLater) {
				t.Fatal("retried although it should have been declined")
			}
			op := h.op(t, running.Op.GetId())
			if op.GetStatus() != v1.OperationStatus_STATUS_ERROR || op.GetUnixTimeEndMs() == 0 {
				t.Fatalf("abandoned retry's op: status=%v end=%d, want ERROR with an end time", op.GetStatus(), op.GetUnixTimeEndMs())
			}
			if msg := op.GetDisplayMessage(); !strings.Contains(msg, "retry abandoned") || !strings.Contains(msg, tc.inReason) || !strings.Contains(msg, "transient") {
				t.Fatalf("abandoned retry's message %q should give the reason (%q) and keep the error", msg, tc.inReason)
			}
			h.checkInvariants(t, nil)
		})
	}
}

// Resets and completions racing must still leave each job one run.
func TestSchedulerConcurrentResetAndCompletion(t *testing.T) {
	for i := 0; i < 25; i++ {
		h := newSchedulerHarness(t)
		plan1, plan2 := backupJob(newBackupTask("plan1", time.Hour)), backupJob(newBackupTask("plan2", time.Hour))
		h.mustSetJobs(t, plan1, plan2)
		runs := h.queued()
		for _, r := range runs {
			h.queue.Remove(r)
		}
		var wg sync.WaitGroup
		for k := range runs {
			wg.Add(2)
			go func() { defer wg.Done(); h.finish(t, &runs[k], nil) }()
			go func() { defer wg.Done(); _ = h.setJobs([]jobDef{plan1, plan2}) }()
		}
		wg.Wait()
		if got := len(h.queued()); got != 2 {
			t.Fatalf("iteration %d: want one run per job, got %d queued", i, got)
		}
		h.checkInvariants(t, nil)
	}
}

// FuzzScheduler drives the scheduler with random sequences of operations and
// checks its invariants after each one. Each step is two bytes: an operation
// and its argument.
func FuzzScheduler(f *testing.F) {
	f.Add([]byte{0, 7, 2, 0, 3, 2, 0, 3, 2, 1, 4, 0, 6, 0, 0, 5, 6, 1})
	f.Add([]byte{0, 15, 1, 1, 2, 0, 2, 1, 3, 2, 8, 0, 0, 0, 3, 0, 7, 1, 0, 15, 6, 0, 6, 1})
	f.Fuzz(func(t *testing.T, prog []byte) {
		h := newSchedulerHarness(t)
		plans := []string{"plan0", "plan1", "plan2"}
		var pool []jobDef
		for _, p := range plans {
			pool = append(pool, backupJob(newBackupTask(p, time.Hour)))
		}
		pool = append(pool, repoJob(newFakeTask(tasks.TaskTypePrune, "repo1", tasks.PlanForSystemTasks, 2*time.Hour)))
		var executing []run

		for i := 0; i+1 < len(prog); i += 2 {
			op, arg := prog[i]%9, int(prog[i+1])
			switch op {
			case 0: // setJobs: arg's low bits pick the jobs; unpicked plans lose their target.
				var defs []jobDef
				for k, d := range pool {
					picked := arg&(1<<k) != 0
					if k < len(plans) {
						h.setTargetGone(plans[k], !picked)
					}
					if picked {
						defs = append(defs, d)
					}
				}
				_ = h.setJobs(defs)
			case 1: // submit a one-off
				_, _ = h.submit(newOneoffTask(plans[arg%len(plans)]), tasks.TaskPriorityInteractive)
			case 2: // dequeue a run to execute
				if runs := h.queued(); len(runs) > 0 {
					r := runs[arg%len(runs)]
					h.queue.Remove(r)
					executing = append(executing, r)
				}
			case 3: // finish an executing run
				if len(executing) > 0 {
					k := arg % len(executing)
					r := executing[k]
					executing = append(executing[:k], executing[k+1:]...)
					h.finish(t, &r, []error{nil, errFailed, retryLater}[arg%3])
				}
			case 4: // cancel a queued run
				if runs := h.queued(); len(runs) > 0 {
					_, _ = h.cancel(runs[arg%len(runs)].Op.GetId(), v1.OperationStatus_STATUS_USER_CANCELLED)
				}
			case 5:
				_ = h.rescheduleJob(pool[arg%len(pool)].key, "fuzz")
			case 6:
				if arg%2 == 0 {
					h.shutdown(nil)
				} else {
					_ = h.start()
				}
			case 7:
				h.clock.Advance(time.Duration(arg) * time.Minute)
			case 8: // a job's task stops or resumes having a next run
				pool[arg%len(pool)].task.(*fakeTask).setNever(arg%2 == 0)
			}
			h.checkInvariants(t, executing)
		}
	})
}
