package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/queue"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// runFactory creates the next run of a task: it asks the task when it should
// next run at or after `at` and records the run's operation, if any.
type runFactory func(t tasks.Task, at time.Time) (tasks.ScheduledTask, error)

// scheduler owns the task queue and decides what runs when. It schedules two
// kinds of work:
//
//   - Jobs are recurring tasks derived from config: each plan's backup, each
//     repo's prune, check and forget, and garbage collection. A job has at most
//     one run in flight, queued or executing. When that run finishes, the job's
//     next run is scheduled from the job's current definition, so a config
//     change made while a run executes takes effect on the following run.
//   - One-offs are tasks submitted once (manual backups, restores, follow-up
//     work). Each runs once and is never rescheduled.
//
// The scheduler does not execute tasks: its owner takes runs with next and
// reports their results with done. What happens to runs is recorded through a
// runRecorder.
type scheduler struct {
	newRun runFactory
	rec    runRecorder
	now    func() time.Time
	// validTarget reports whether the repo and plan a task targets still exist.
	validTarget func(tasks.Task) error

	mu      sync.Mutex
	queue   *queue.TimePriorityQueue[run]
	stopped bool
	jobs    map[jobKey]*job
}

func newScheduler(newRun runFactory, rec runRecorder, now func() time.Time, validTarget func(tasks.Task) error) *scheduler {
	return &scheduler{
		newRun:      newRun,
		rec:         rec,
		now:         now,
		validTarget: validTarget,
		queue:       queue.NewTimePriorityQueue[run](),
		jobs:        make(map[jobKey]*job),
	}
}

// jobKey identifies a job. Plan jobs are keyed by plan, so moving a plan to
// another repo changes the job's definition rather than creating a new job.
// Repo jobs are keyed by repo.
type jobKey struct {
	taskType string
	repoID   string
	planID   string
}

func planJobKey(taskType, planID string) jobKey { return jobKey{taskType: taskType, planID: planID} }
func repoJobKey(taskType, repoID string) jobKey { return jobKey{taskType: taskType, repoID: repoID} }

func (k jobKey) String() string {
	switch {
	case k.planID != "":
		return fmt.Sprintf("%s for plan %q", k.taskType, k.planID)
	case k.repoID != "":
		return fmt.Sprintf("%s for repo %q", k.taskType, k.repoID)
	default:
		return k.taskType
	}
}

// jobDef is a job's definition.
type jobDef struct {
	key      jobKey
	task     tasks.Task
	priority int
}

type job struct {
	def     jobDef
	lastSeq uint64 // sequence number of the job's most recent run.
	current uint64 // sequence number of the run in flight, 0 if none.
}

// run is a run of a task, queued or executing.
type run struct {
	tasks.ScheduledTask
	priority   int
	job        *job   // the job this is a run of; nil for a one-off.
	seq        uint64 // sequence number within job.
	retryCount int    // number of times this run has been retried.
	callbacks  []func(error)
	// pristineOp is the run's operation as created, restored for a retry.
	pristineOp *v1.Operation
}

func (r run) Eq(other run) bool {
	return r.ScheduledTask.Eq(other.ScheduledTask)
}

func (r run) Less(other run) bool {
	return r.ScheduledTask.Less(other.ScheduledTask)
}

// liveJobLocked returns the job r is the in-flight run of, or nil if r is a
// one-off or a stale run of a job that was dropped or replaced since. Caller
// must hold s.mu.
func (s *scheduler) liveJobLocked(r *run) *job {
	if r.job == nil || s.jobs[r.job.def.key] != r.job || r.job.current != r.seq {
		return nil
	}
	return r.job
}

type discardedRun struct {
	run run
	err error
}

func notifyDiscarded(discarded []discardedRun) {
	for _, d := range discarded {
		fireCallbacks(d.run.callbacks, d.err)
	}
}

func fireCallbacks(callbacks []func(error), err error) {
	for _, cb := range callbacks {
		go cb(err)
	}
}

// start resumes scheduling after shutdown: every job without a run in flight
// gets one.
func (s *scheduler) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = false
	var errs []error
	for _, j := range s.jobs {
		if j.current == 0 {
			if err := s.scheduleJobLocked(j, s.now()); err != nil {
				errs = append(errs, fmt.Errorf("schedule %s: %w", j.def.key, err))
			}
		}
	}
	return errors.Join(errs...)
}

// setJobs replaces the set of jobs with defs. Every queued job run is
// replaced by one from its job's new definition; a job whose run is executing
// keeps it, and schedules from the new definition when it finishes. Jobs not
// in defs are dropped. Queued one-offs whose repo or plan no longer exists are
// cancelled. While stopped, the job set is updated but nothing is queued
// until start.
func (s *scheduler) setJobs(defs []jobDef) error {
	s.mu.Lock()
	discarded, err := s.setJobsLocked(defs)
	s.mu.Unlock()

	notifyDiscarded(discarded)
	return err
}

func (s *scheduler) setJobsLocked(defs []jobDef) ([]discardedRun, error) {
	var discarded []discardedRun
	s.queue.Filter(func(r *run) bool {
		if r.job != nil {
			if j := s.liveJobLocked(r); j != nil {
				j.current = 0
			}
			discarded = append(discarded, discardedRun{run: *r, err: fmt.Errorf("%w: schedule reset", tasks.TaskCancelledError{})})
			return false
		}
		if err := s.validTarget(r.Task); err != nil {
			discarded = append(discarded, discardedRun{run: *r, err: fmt.Errorf("%w: %w", tasks.TaskCancelledError{}, err)})
			return false
		}
		return true
	})
	s.rec.discarded(discarded)

	jobs := make(map[jobKey]*job, len(defs))
	order := make([]*job, 0, len(defs))
	for _, d := range defs {
		j := s.jobs[d.key]
		if j == nil {
			j = &job{}
		}
		j.def = d
		jobs[d.key] = j
		order = append(order, j)
	}
	s.jobs = jobs

	if s.stopped {
		return discarded, nil
	}
	for _, j := range order {
		if j.current != 0 {
			continue // executing; done schedules its next run.
		}
		if err := s.scheduleJobLocked(j, s.now()); err != nil {
			return discarded, fmt.Errorf("schedule %s: %w", j.def.key, err)
		}
	}
	return discarded, nil
}

// rescheduleJob replaces the job's queued run with a fresh one from its
// definition, for example after a plan is paused. If the job's run is
// executing, nothing changes: its next run is scheduled when it finishes.
func (s *scheduler) rescheduleJob(key jobKey, reason string) error {
	s.mu.Lock()
	j := s.jobs[key]
	if j == nil || s.stopped {
		s.mu.Unlock()
		return nil
	}
	var discarded []discardedRun
	if j.current != 0 {
		s.queue.Filter(func(r *run) bool {
			if r.job == j && r.seq == j.current {
				discarded = append(discarded, discardedRun{run: *r, err: fmt.Errorf("%w: %s", tasks.TaskCancelledError{}, reason)})
				return false
			}
			return true
		})
		if len(discarded) == 0 {
			s.mu.Unlock()
			return nil // executing.
		}
		j.current = 0
		s.rec.discarded(discarded)
	}
	err := s.scheduleJobLocked(j, s.now())
	s.mu.Unlock()

	notifyDiscarded(discarded)
	return err
}

// submit queues a one-off task's run and returns its operation ID, or 0 when
// the task produced no operation or never runs.
func (s *scheduler) submit(t tasks.Task, priority int, callbacks ...func(error)) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enqueueLocked(t, priority, s.now(), nil, callbacks)
}

func (s *scheduler) scheduleJobLocked(j *job, at time.Time) error {
	_, err := s.enqueueLocked(j.def.task, j.def.priority, at, j, nil)
	return err
}

func (s *scheduler) enqueueLocked(t tasks.Task, priority int, at time.Time, j *job, callbacks []func(error)) (int64, error) {
	if s.stopped {
		return 0, fmt.Errorf("schedule task %q: %w", t.Name(), ErrOrchestratorStopped)
	}

	next, err := s.newRun(t, at)
	if err != nil {
		return 0, err
	}
	if next.Eq(tasks.NeverScheduledTask) {
		fireCallbacks(callbacks, nil)
		return 0, nil
	}

	r := run{
		ScheduledTask: next,
		priority:      priority,
		callbacks:     callbacks,
	}
	if next.Op != nil {
		r.pristineOp = proto.Clone(next.Op).(*v1.Operation)
	}
	if j != nil {
		j.lastSeq++
		j.current = j.lastSeq
		r.job, r.seq = j, j.current
	}

	s.queue.Enqueue(next.RunAt, priority, r)
	zap.L().Info("scheduled task", zap.String("task", t.Name()), zap.String("runAt", next.RunAt.Format(time.RFC3339)))
	return next.Op.GetId(), nil
}

// next blocks until a run is due or ctx is done, returning false in that case.
func (s *scheduler) next(ctx context.Context) (run, bool) {
	r := s.queue.Dequeue(ctx)
	return r, r.Task != nil
}

// done records that r finished with err. A run that asked to be retried is
// requeued if its repo and plan still exist (and, for a job, the job still
// wants this run), and done returns true. A retry that can't happen is
// recorded on the run's operation. Otherwise a job schedules its next run, a
// one-off is finished, and the run's callbacks fire.
func (s *scheduler) done(r *run, err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	j := s.liveJobLocked(r)
	stale := r.job != nil && j == nil // its job was dropped or replaced while it ran.

	var retryErr *tasks.TaskRetryError
	if errors.As(err, &retryErr) {
		reason := s.whyNoRetryLocked(r, stale)
		if reason == "" {
			s.retryLocked(r, retryErr)
			return true
		}
		zap.L().Info("not retrying task", zap.String("task", r.Task.Name()), zap.String("reason", reason))
		s.rec.retryAbandoned(r, reason)
	}
	fireCallbacks(r.callbacks, err)

	if j == nil {
		return false // one-off finished, or stale.
	}
	j.current = 0
	// After shutdown this is refused with ErrOrchestratorStopped; start
	// schedules the job instead.
	if err := s.scheduleJobLocked(j, s.now()); err != nil && !errors.Is(err, ErrOrchestratorStopped) {
		zap.L().Error("schedule next run", zap.Stringer("job", j.def.key), zap.Error(err))
	}
	return false
}

// whyNoRetryLocked returns why r can't be retried, or "" if it can.
func (s *scheduler) whyNoRetryLocked(r *run, stale bool) string {
	switch {
	case s.stopped:
		return "interrupted by shutdown"
	case stale:
		return "its scheduled job was removed or replaced"
	}
	if err := s.validTarget(r.Task); err != nil {
		return err.Error()
	}
	return ""
}

// retryLocked requeues r, with its operation restored, after its backoff.
func (s *scheduler) retryLocked(r *run, retryErr *tasks.TaskRetryError) {
	r.retryCount++
	delay := retryErr.Backoff(r.retryCount)
	r.RunAt = s.now().Add(delay)
	if r.pristineOp != nil {
		r.Op = proto.Clone(r.pristineOp).(*v1.Operation)
	}
	s.rec.retrying(r, delay)
	s.queue.Enqueue(r.RunAt, r.priority, *r)

	zap.L().Info("retrying task",
		zap.String("task", r.Task.Name()),
		zap.String("runAt", r.RunAt.Format(time.RFC3339)),
		zap.Duration("delay", delay))
}

// cancel cancels the queued run with operation ID opID, recording status on
// its operation. A job schedules its following run. It reports false if no
// such run is queued.
func (s *scheduler) cancel(opID int64, status v1.OperationStatus) (bool, error) {
	s.mu.Lock()
	r, removed := s.queue.RemoveFunc(func(r run) bool {
		return r.Op != nil && r.Op.GetId() == opID
	})
	if !removed {
		s.mu.Unlock()
		return false, nil
	}

	j := s.liveJobLocked(&r)
	if j != nil {
		j.current = 0
	}
	err := s.rec.cancelled(&r, status)
	if err == nil && j != nil && !s.stopped {
		if e := s.scheduleJobLocked(j, r.RunAt); e != nil {
			err = fmt.Errorf("schedule run after cancelled one: %w", e)
		}
	}
	s.mu.Unlock()

	fireCallbacks(r.callbacks, fmt.Errorf("%w: operation cancelled with status %v", tasks.TaskCancelledError{}, status))
	return true, err
}

// shutdown stops scheduling and discards every queued run. cause is recorded
// on the discarded runs' errors.
func (s *scheduler) shutdown(cause error) {
	if cause == nil {
		cause = context.Canceled
	}
	cancelErr := fmt.Errorf("%w: %w: %w", tasks.TaskCancelledError{}, ErrOrchestratorStopped, cause)

	s.mu.Lock()
	s.stopped = true
	removed := s.queue.Reset()
	discarded := make([]discardedRun, 0, len(removed))
	for i := range removed {
		if j := s.liveJobLocked(&removed[i]); j != nil {
			j.current = 0
		}
		discarded = append(discarded, discardedRun{run: removed[i], err: cancelErr})
	}
	s.rec.discarded(discarded)
	s.mu.Unlock()

	notifyDiscarded(discarded)
}
