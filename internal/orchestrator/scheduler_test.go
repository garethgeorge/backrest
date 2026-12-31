package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

func TestSchedulerRescheduleManaged(t *testing.T) {
	t.Parallel()

	newFixture := func(t *testing.T, initialNow time.Time) (*Orchestrator, *oplog.OpLog, func(time.Time), func(managedTaskKey) error) {
		t.Helper()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := &v1.Plan{
			Id:    "plan1",
			Repo:  repo1.Id,
			Paths: []string{"/tmp/dummy"},
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
				Clock:    v1.Schedule_CLOCK_LOCAL,
			},
		}
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		}
		orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)
		var clockMu sync.Mutex
		cur := initialNow
		orch.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return cur
		}
		setNow := func(next time.Time) {
			clockMu.Lock()
			cur = next
			clockMu.Unlock()
		}
		if err := orch.ScheduleDefaultTasks(cfg); err != nil {
			t.Fatalf("ScheduleDefaultTasks: %v", err)
		}
		reschedule := func(k managedTaskKey) error {
			orch.mu.Lock()
			defer orch.mu.Unlock()
			return orch.rescheduleScheduleLocked(k)
		}
		return orch, opLog, setNow, reschedule
	}

	plan1Key := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}

	t.Run("queued managed task is replaced and old op deleted", func(t *testing.T) {
		t.Parallel()
		orch, opLog, setNow, reschedule := newFixture(t, time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC))
		initial := queuedBackups(orch, "plan1")
		if len(initial) != 1 {
			t.Fatalf("expected 1 queued backup, got %d", len(initial))
		}
		oldOpID := initial[0].Op.GetId()
		setNow(time.Date(2026, 1, 1, 11, 15, 0, 0, time.UTC))

		if err := reschedule(plan1Key); err != nil {
			t.Fatalf("rescheduleManaged(queued): %v", err)
		}
		if _, err := opLog.Get(oldOpID); !errors.Is(err, oplog.ErrNotExist) {
			t.Fatalf("expected old queued op %d to be deleted, got err=%v", oldOpID, err)
		}
		rescheduled := queuedBackups(orch, "plan1")
		wantRunAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		if len(rescheduled) != 1 || !rescheduled[0].RunAt.Equal(wantRunAt) {
			t.Fatalf("rescheduled = %+v, want 1 entry at %v", rescheduled, wantRunAt)
		}
	})

	t.Run("running managed task is not duplicated and completion reschedules it", func(t *testing.T) {
		t.Parallel()
		orch, _, setNow, reschedule := newFixture(t, time.Date(2026, 1, 1, 11, 15, 0, 0, time.UTC))
		running := queuedBackups(orch, "plan1")[0]
		orch.queue.Remove(running)
		setNow(time.Date(2026, 1, 1, 13, 15, 0, 0, time.UTC))

		if err := reschedule(plan1Key); err != nil {
			t.Fatalf("rescheduleManaged(running): %v", err)
		}
		if got := queuedBackups(orch, "plan1"); len(got) != 0 {
			t.Fatalf("expected 0 queued backups while running, got %d", len(got))
		}

		orch.handleCompletion(context.Background(), running, nil)
		afterComplete := queuedBackups(orch, "plan1")
		want := time.Date(2026, 1, 1, 14, 0, 0, 0, time.UTC)
		if len(afterComplete) != 1 || !afterComplete[0].RunAt.Equal(want) {
			t.Fatalf("after completion = %+v, want 1 entry at %v", afterComplete, want)
		}
	})

	t.Run("absent key is a no-op and removed key drops queued without rescheduling", func(t *testing.T) {
		t.Parallel()
		orch, _, _, reschedule := newFixture(t, time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC))
		if err := reschedule(managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "does-not-exist"}); err != nil {
			t.Fatalf("rescheduleManaged(absent): %v", err)
		}
		orch.mu.Lock()
		delete(orch.schedules, plan1Key)
		orch.mu.Unlock()

		if err := reschedule(plan1Key); err != nil {
			t.Fatalf("rescheduleManaged(removed): %v", err)
		}
		if got := queuedBackups(orch, "plan1"); len(got) != 0 {
			t.Fatalf("expected 0 queued backups after removal from managed, got %d", len(got))
		}
	})
}

func TestSchedulerManagedMaintenanceNoRetryWhenRepoBecomesRemote(t *testing.T) {
	t.Parallel()

	for _, taskType := range []string{
		tasks.TaskTypePrune,
		tasks.TaskTypeCheck,
		tasks.TaskTypeScheduledForget,
	} {
		t.Run(taskType, func(t *testing.T) {
			t.Parallel()

			repo1 := makeTestRepo(t, "repo1")
			cfg := &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{repo1},
			}

			orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

			var running *jobHandle
			for _, e := range orch.queue.GetAll() {
				if e.isManaged() && e.Task.Type() == taskType {
					running = e
					break
				}
			}
			if running == nil || running.Task == nil {
				t.Fatalf("expected initial managed %s task", taskType)
			}
			orch.queue.Remove(running)

			// Switch repo1 to remote-managed (same ID and GUID, non-empty OriginInstanceId).
			remoteCfg := proto.Clone(cfg).(*v1.Config)
			remoteCfg.Repos[0].OriginInstanceId = "peer-instance"
			if err := orch.applyConfig(remoteCfg); err != nil {
				t.Fatalf("applyConfig(remote): %v", err)
			}

			retryErr := &tasks.TaskRetryError{
				Err:     errors.New("transient error"),
				Backoff: func(int) time.Duration { return time.Minute },
			}
			if retried := orch.handleCompletion(context.Background(), running, retryErr); retried {
				t.Fatalf("managed %s task must not retry after repo becomes remote-managed", taskType)
			}
			stored, err := orch.OpLog.Get(running.Op.Id)
			if err != nil {
				t.Fatalf("OpLog.Get(%d): %v", running.Op.Id, err)
			}
			if stored.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
				t.Fatalf("unretried %s op status = %v, want STATUS_SYSTEM_CANCELLED", taskType, stored.Status)
			}

			for _, e := range orch.queue.GetAll() {
				if e.Task.Type() == taskType {
					t.Fatalf("unexpected queued %s task for remote-managed repo", taskType)
				}
			}
		})
	}
}

func TestSchedulerRunLoopShutdownDoesNotInsertSpuriousPendingOp(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}

	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)

	started := make(chan struct{})
	release := make(chan struct{})
	var managedRuns atomic.Int32
	managedTask := &testTask{
		BaseTask: tasks.BaseTask{
			TaskType:   "test_managed",
			TaskName:   "managed test task",
			TaskRepo:   repo1,
			TaskPlanID: tasks.PlanForSystemTasks,
		},
		onNext: func(cur time.Time) *time.Time {
			runAt := cur.Add(-time.Second)
			return &runAt
		},
		onRun: func() error {
			if managedRuns.Add(1) == 1 {
				close(started)
				<-release
			}
			return nil
		},
	}
	// Wrap testTask so Next produces an Operation.
	opManagedTask := &opProducingTask{
		inner: managedTask,
		protoOp: &v1.Operation{
			Op: &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		},
	}
	spec := managedTaskSpec{
		Key:      managedTaskKey{taskType: "test_managed", targetID: "repo1"},
		Task:     opManagedTask,
		Priority: tasks.TaskPriorityInteractive,
	}
	orch.mu.Lock()
	orch.reconcileSchedulesLocked([]managedTaskSpec{spec})
	orch.mu.Unlock()
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		orch.runLoop(ctx)
		orch.shutdownQueue(ctx)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for managed task to start")
	}

	// Track any STATUS_PENDING op inserted after shutdown begins.
	sub := opLog.Subscribe()
	defer opLog.Unsubscribe(sub)

	// Cancel RunLoop context while the managed task is actively running, then let it finish.
	cancel()
	close(release)

	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunLoop shutdown")
	}

	var addedPendingAfterCancel int
	for _, ev := range sub.Drain() {
		if ev.Event != oplog.OPERATION_ADDED {
			continue
		}
		for _, op := range ev.Ops {
			if op.Status == v1.OperationStatus_STATUS_PENDING {
				addedPendingAfterCancel++
			}
		}
	}
	if addedPendingAfterCancel != 0 {
		t.Fatalf("expected 0 STATUS_PENDING ops added during shutdown, got %d", addedPendingAfterCancel)
	}
}

type opProducingTask struct {
	inner   *testTask
	protoOp *v1.Operation
}

func (t *opProducingTask) Name() string               { return t.inner.Name() }
func (t *opProducingTask) Type() string               { return t.inner.Type() }
func (t *opProducingTask) PlanID() string             { return t.inner.PlanID() }
func (t *opProducingTask) RepoID() string             { return t.inner.RepoID() }
func (t *opProducingTask) Repo() *v1.Repo             { return t.inner.Repo() }
func (t *opProducingTask) RequiresPlanInConfig() bool { return t.inner.RequiresPlanInConfig() }
func (t *opProducingTask) Scope() v1.Hook_Scope       { return t.inner.Scope() }
func (t *opProducingTask) Run(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
	return t.inner.Run(ctx, st, runner)
}
func (t *opProducingTask) Next(now time.Time, sctx tasks.ScheduleContext) (tasks.ScheduledTask, error) {
	st, err := t.inner.Next(now, sctx)
	if err != nil || st.Eq(tasks.NeverScheduledTask) {
		return st, err
	}
	st.Task = t
	st.Op = proto.Clone(t.protoOp).(*v1.Operation)
	return st, nil
}

func TestApplyConfigBuildFailureLeavesConfigUntouched(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

	// Populate repoOrchestrators cache and pausedPlans to verify neither is mutated on error.
	sentinelRepoOrch := &repo.RepoOrchestrator{}
	orch.mu.Lock()
	orch.repoOrchestrators[repo1.Id] = sentinelRepoOrch
	orch.mu.Unlock()
	if _, err := orch.PausePlan(plan1.Id, time.Hour); err != nil {
		t.Fatalf("PausePlan: %v", err)
	}

	badCfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans: []*v1.Plan{
			{Id: "orphan-plan", Repo: "missing-repo"},
		},
	}
	if err := orch.applyConfig(badCfg); err == nil {
		t.Fatal("expected applyConfig to fail for plan referencing missing repo")
	}

	if gotCfg := orch.Config(); !proto.Equal(gotCfg, cfg) {
		t.Fatalf("o.config mutated on buildConfigTasks failure:\ngot:  %v\nwant: %v", gotCfg, cfg)
	}
	if orch.PlanPausedUntil(plan1.Id).IsZero() {
		t.Fatal("expected plan1 pause to remain intact after failed applyConfig")
	}
	orch.mu.Lock()
	cached := orch.repoOrchestrators[repo1.Id]
	orch.mu.Unlock()
	if cached != sentinelRepoOrch {
		t.Fatal("expected repoOrchestrators cache to remain intact after failed applyConfig")
	}
	if backups := queuedBackups(orch, plan1.Id); len(backups) != 1 {
		t.Fatalf("expected existing queued backup for plan1 to remain, got %d", len(backups))
	}
}

func TestSyncMetricSeriesSkippedWhenStoppedOrError(t *testing.T) {
	scrapeMetrics := func() string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/metrics", nil)
		metric.GetRegistry().Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}

	t.Run("skipped when scheduler is stopped", func(t *testing.T) {
		repo1 := makeTestRepo(t, "metrics-base-stopped")
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
		}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)
		orch.mu.Lock()
		orch.stopped = true
		orch.mu.Unlock()

		stoppedRepo := makeTestRepo(t, "metrics-stopped-never-sync")
		stoppedCfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{stoppedRepo},
		}
		if err := orch.applyConfig(stoppedCfg); err != nil {
			t.Fatalf("applyConfig while stopped: %v", err)
		}
		if got := orch.Config(); !proto.Equal(got, cfg) {
			t.Fatal("expected o.config to stay unchanged when scheduler is stopped")
		}
		if body := scrapeMetrics(); strings.Contains(body, "metrics-stopped-never-sync") {
			t.Fatal("syncMetricSeries should not register series when SyncManaged is stopped")
		}
	})

	t.Run("skipped when buildConfigTasks fails", func(t *testing.T) {
		repo1 := makeTestRepo(t, "metrics-base-builderr")
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
		}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		orphanRepo := makeTestRepo(t, "metrics-builderr-never-sync")
		errCfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{orphanRepo},
			Plans: []*v1.Plan{{
				Id:    "orphan-plan",
				Repo:  "missing-repo",
				Paths: []string{"/tmp/dummy"},
			}},
		}
		if err := orch.applyConfig(errCfg); err == nil {
			t.Fatal("expected applyConfig to fail on missing repo")
		}
		if body := scrapeMetrics(); strings.Contains(body, "metrics-builderr-never-sync") {
			t.Fatal("syncMetricSeries should not register series when buildConfigTasks fails")
		}
	})

	t.Run("synced when SyncManaged commits with partial schedule error", func(t *testing.T) {
		repo1 := makeTestRepo(t, "metrics-base-partial")
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
		}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		partialRepo := makeTestRepo(t, "metrics-partial-synced")
		badPlan := &v1.Plan{
			Id:    "bad-cron-plan",
			Repo:  partialRepo.Id,
			Paths: []string{"/tmp/dummy"},
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "not a valid cron"},
			},
		}
		partialCfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{partialRepo},
			Plans:    []*v1.Plan{badPlan},
		}
		if err := orch.applyConfig(partialCfg); err == nil {
			t.Fatal("expected applyConfig to fail on invalid cron schedule")
		}
		if body := scrapeMetrics(); !strings.Contains(body, "metrics-partial-synced") {
			t.Fatal("expected syncMetricSeries to sync committed partial config")
		}
	})
}

func TestCollectGarbageTaskPreservesFirstRunAcrossReloadAndClockJump(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}

	orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

	findGC := func() *jobHandle {
		t.Helper()
		for _, e := range orch.queue.GetAll() {
			if e.isManaged() && e.Task.Type() == tasks.TaskTypeCollectGarbage {
				return e
			}
		}
		t.Fatal("collect_garbage task not found in queue")
		return nil
	}

	// Anchor startup clock deterministically via rescheduleOnClockJump before GC has run.
	startupTime := time.Date(2026, 6, 1, 11, 58, 0, 0, time.UTC)
	orch.now = func() time.Time { return startupTime }
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump(startup): %v", err)
	}
	initialGC := findGC()
	if want := startupTime.Add(time.Second); !initialGC.RunAt.Equal(want) {
		t.Fatalf("initial GC RunAt = %v, want %v", initialGC.RunAt, want)
	}

	// Config reload before initial GC has executed carries forward the exact
	// queued GC entry without resetting or deferring its startup delay.
	earlyReloadTime := time.Date(2026, 6, 1, 11, 59, 0, 0, time.UTC)
	orch.now = func() time.Time { return earlyReloadTime }
	earlyCfg := proto.Clone(cfg).(*v1.Config)
	earlyCfg.Plans = []*v1.Plan{makeTestPlan("plan0", repo1.Id)}
	if err := orch.applyConfig(earlyCfg); err != nil {
		t.Fatalf("applyConfig(early): %v", err)
	}
	earlyGC := findGC()
	if earlyGC.Task != initialGC.Task || !earlyGC.RunAt.Equal(initialGC.RunAt) {
		t.Fatalf("GC reloaded before first run = (%p, %v), want unchanged (%p, %v)",
			earlyGC.Task, earlyGC.RunAt, initialGC.Task, initialGC.RunAt)
	}

	// Simulate dequeuing, running, and completing GC so ranOnce flips to true
	// and the next run is scheduled for +24h.
	reloadTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	orch.now = func() time.Time { return reloadTime }
	orch.queue.Remove(earlyGC)
	if err := orch.RunTask(context.Background(), earlyGC.ScheduledTask); err != nil {
		t.Fatalf("RunTask(gc): %v", err)
	}
	orch.handleCompletion(context.Background(), earlyGC, nil)

	// Subsequent config reload must keep the carried-forward GC entry untouched.
	updatedCfg := proto.Clone(cfg).(*v1.Config)
	updatedCfg.Plans = []*v1.Plan{makeTestPlan("plan1", repo1.Id)}
	if err := orch.applyConfig(updatedCfg); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}
	reloadedGC := findGC()
	if want := reloadTime.Add(24 * time.Hour); reloadedGC.Task != initialGC.Task || !reloadedGC.RunAt.Equal(want) {
		t.Fatalf("GC after config reload = (%p, %v), want (%p, %v)",
			reloadedGC.Task, reloadedGC.RunAt, initialGC.Task, want)
	}

	// Clock jump reschedule must also preserve ranOnce=true (+24h) on the same Task.
	jumpTime := reloadTime.Add(30 * time.Minute)
	orch.now = func() time.Time { return jumpTime }
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}
	jumpedGC := findGC()
	if want := jumpTime.Add(24 * time.Hour); jumpedGC.Task != initialGC.Task || !jumpedGC.RunAt.Equal(want) {
		t.Fatalf("GC after clock jump = (%p, %v), want (%p, %v)",
			jumpedGC.Task, jumpedGC.RunAt, initialGC.Task, want)
	}
}

func TestCancelQueuedStatsTaskSystemCancelledDoesNotResurrect(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}

	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)

	statsOpID, err := orch.ScheduleTask(
		tasks.NewStatsTask(repo1, tasks.PlanForSystemTasks, false),
		tasks.TaskPriorityStats,
	)
	if err != nil || statsOpID == 0 {
		t.Fatalf("ScheduleTask(stats): id=%d err=%v", statsOpID, err)
	}

	if err := orch.CancelOperation(statsOpID, v1.OperationStatus_STATUS_SYSTEM_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	op, err := opLog.Get(statsOpID)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("stats op status = %v, want STATUS_SYSTEM_CANCELLED", op.Status)
	}

	// Ensure no replacement StatsTask was enqueued or added to the oplog.
	for _, e := range orch.queue.GetAll() {
		if e.Task.Type() == tasks.TaskTypeStats {
			t.Fatalf("cancelled StatsTask(force: false) was resurrected in queue: %+v", e)
		}
	}
	statsOps := 0
	if err := opLog.Query(oplog.SelectAll, func(o *v1.Operation) error {
		if o.GetOperationStats() != nil {
			statsOps++
		}
		return nil
	}); err != nil {
		t.Fatalf("opLog.Query: %v", err)
	}
	if statsOps != 1 {
		t.Fatalf("expected exactly 1 stats op in oplog, got %d", statsOps)
	}
}

func TestSchedulerCancelOperationBridgesDequeueToRunWindow(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)

	var observedCtxErr error
	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "dequeue-window backup",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now().Add(time.Hour),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(ctx context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			observedCtxErr = ctx.Err()
			return ctx.Err()
		},
	}

	opID, err := orch.ScheduleTask(task, tasks.TaskPriorityInteractive)
	if err != nil || opID == 0 {
		t.Fatalf("ScheduleTask: id=%d err=%v", opID, err)
	}

	// Simulate runLoop dequeuing the job from o.queue before RunTask registers cancel.
	job, removed := orch.queue.RemoveFunc(func(j *jobHandle) bool {
		return j != nil && j.Op != nil && j.Op.GetId() == opID
	})
	if !removed {
		t.Fatalf("expected queued job for op %d", opID)
	}

	// Cancelling an unrelated/unknown opID must not leak into cancels.
	if err := orch.CancelOperation(999999, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation(unknown): %v", err)
	}

	// User cancels during the dequeue-to-run window.
	if err := orch.CancelOperation(opID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	// runLoop now executes the dequeued job.
	runErr := orch.runJob(context.Background(), job, true)
	orch.handleCompletion(context.Background(), job, runErr)

	if observedCtxErr != nil {
		t.Fatalf("expected dequeued pre-cancelled task body not to execute, got ctx.Err()=%v", observedCtxErr)
	}
	stored, err := opLog.Get(opID)
	if err != nil {
		t.Fatalf("opLog.Get(%d): %v", opID, err)
	}
	if stored.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Fatalf("stored status = %v, want STATUS_USER_CANCELLED", stored.Status)
	}
	if !strings.Contains(stored.DisplayMessage, "note: task was cancelled by user request") {
		t.Fatalf("DisplayMessage = %q, want user cancellation note", stored.DisplayMessage)
	}

	stillActive := orch.cancels.Has(opID)
	unknownLeaked := orch.cancels.Has(999999)
	if stillActive || unknownLeaked {
		t.Fatalf("expected opID %d and unknown opID removed from cancels (stillActive=%v unknownLeaked=%v)", opID, stillActive, unknownLeaked)
	}
}

func TestCancelOperationEdgeCases(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	t.Run("opID 0 is a no-op", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}})
		if err := orch.CancelOperation(0, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
			t.Fatalf("CancelOperation(0): %v", err)
		}
	})

	t.Run("STATUS_UNKNOWN normalizes to STATUS_USER_CANCELLED", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		})
		opID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
			BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "norm test", TaskRepo: repo1, TaskPlanID: plan1.Id},
			RunAt:    fixedNow.Add(time.Hour),
			ProtoOp:  &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
			Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
		}, tasks.TaskPriorityInteractive)
		if err != nil || opID == 0 {
			t.Fatalf("ScheduleTask: id=%d err=%v", opID, err)
		}
		if err := orch.CancelOperation(opID, v1.OperationStatus_STATUS_UNKNOWN); err != nil {
			t.Fatalf("CancelOperation: %v", err)
		}
		stored, err := opLog.Get(opID)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if stored.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
			t.Fatalf("status = %v, want STATUS_USER_CANCELLED", stored.Status)
		}
	})

	t.Run("cancelOp error still reschedules managed task but not unmanaged task", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := &v1.Plan{
			Id:    "plan1",
			Repo:  repo1.Id,
			Paths: []string{"/tmp/dummy"},
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
				Clock:    v1.Schedule_CLOCK_LOCAL,
			},
		}
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
			Plans:    []*v1.Plan{plan1},
		})

		// Delete the managed backup's op from oplog so cancelOp returns ErrNotExist.
		managedBackup := queuedBackups(orch, "plan1")[0]
		if err := opLog.Delete(managedBackup.Op.GetId()); err != nil {
			t.Fatal(err)
		}
		if err := orch.CancelOperation(managedBackup.Op.GetId(), v1.OperationStatus_STATUS_USER_CANCELLED); err == nil {
			t.Fatal("expected CancelOperation to report cancelOp error")
		}
		if after := queuedBackups(orch, "plan1"); len(after) != 1 || after[0].Op.GetId() == managedBackup.Op.GetId() {
			t.Fatalf("expected managed backup to still reschedule despite cancelOp error, got %+v", after)
		}

		// Repeat for an unmanaged repeating test task: must NOT reschedule on cancelOp error.
		var nextCalls atomic.Int32
		unmanaged := &opProducingTask{
			inner: &testTask{
				BaseTask: tasks.BaseTask{TaskType: "custom", TaskName: "custom", TaskRepo: repo1, TaskPlanID: tasks.PlanForSystemTasks},
				onNext: func(cur time.Time) *time.Time {
					nextCalls.Add(1)
					at := cur.Add(time.Hour)
					return &at
				},
			},
			protoOp: &v1.Operation{Op: &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}}},
		}
		opID, err := orch.ScheduleTask(unmanaged, tasks.TaskPriorityDefault)
		if err != nil || opID == 0 {
			t.Fatalf("ScheduleTask: id=%d err=%v", opID, err)
		}
		if err := opLog.Delete(opID); err != nil {
			t.Fatal(err)
		}
		if err := orch.CancelOperation(opID, v1.OperationStatus_STATUS_USER_CANCELLED); err == nil {
			t.Fatal("expected CancelOperation error for deleted unmanaged op")
		}
		if nextCalls.Load() != 1 {
			t.Fatalf("expected unmanaged task not to reschedule on cancelOp error, nextCalls=%d", nextCalls.Load())
		}
	})
}

func TestHandleCompletionSupersededManagedRetryFinalizesOp(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		pendingStatus v1.OperationStatus
		wantStatus    v1.OperationStatus
	}{
		{"without pending cancel marks STATUS_SYSTEM_CANCELLED", v1.OperationStatus_STATUS_UNKNOWN, v1.OperationStatus_STATUS_SYSTEM_CANCELLED},
		{"with pending user cancel marks STATUS_USER_CANCELLED", v1.OperationStatus_STATUS_USER_CANCELLED, v1.OperationStatus_STATUS_USER_CANCELLED},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo1 := makeTestRepo(t, "repo1")
			plan1 := makeTestPlan("plan1", repo1.Id)
			orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{repo1},
				Plans:    []*v1.Plan{plan1},
			})

			stale := queuedBackups(orch, "plan1")[0]
			orch.queue.Remove(stale)

			// Supersede the schedule slot's current job and optionally record a pending cancel.
			orch.mu.Lock()
			stale.slot.current = &jobHandle{}
			orch.mu.Unlock()
			if tc.pendingStatus != v1.OperationStatus_STATUS_UNKNOWN {
				orch.cancels.Cancel(stale.Op.GetId(), tc.pendingStatus)
			}

			retryErr := &tasks.TaskRetryError{
				Err:     errors.New("transient"),
				Backoff: func(int) time.Duration { return time.Minute },
			}
			if retried := orch.handleCompletion(context.Background(), stale, retryErr); retried {
				t.Fatal("superseded managed job must not retry")
			}

			stored, err := opLog.Get(stale.Op.GetId())
			if err != nil {
				t.Fatalf("opLog.Get: %v", err)
			}
			if stored.Status != tc.wantStatus {
				t.Fatalf("stored status = %v, want %v", stored.Status, tc.wantStatus)
			}
		})
	}
}

func TestReconcileManagedTombstones(t *testing.T) {
	t.Parallel()

	t.Run("remove while running creates tombstone and completion cleans it up", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}, Plans: []*v1.Plan{plan1}}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		running := queuedBackups(orch, "plan1")[0]
		orch.queue.Remove(running)

		noPlanCfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}
		if err := orch.applyConfig(noPlanCfg); err != nil {
			t.Fatalf("applyConfig(noPlan): %v", err)
		}

		plan1Key := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}
		orch.mu.Lock()
		slot := orch.schedules[plan1Key]
		orch.mu.Unlock()
		if slot == nil || slot.spec.Task != nil || slot.current != running {
			t.Fatalf("expected drain slot with current=%p, got %+v", running, slot)
		}

		orch.handleCompletion(context.Background(), running, nil)
		orch.mu.Lock()
		_, stillPresent := orch.schedules[plan1Key]
		orch.mu.Unlock()
		if stillPresent {
			t.Fatal("expected drain slot to be deleted after in-flight run completed")
		}
	})

	t.Run("remove then re-add while running preserves current job without duplicating run", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		plan1 := makeTestPlan("plan1", repo1.Id)
		cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}, Plans: []*v1.Plan{plan1}}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		running := queuedBackups(orch, "plan1")[0]
		orch.queue.Remove(running)

		if err := orch.applyConfig(&v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}); err != nil {
			t.Fatalf("applyConfig(remove): %v", err)
		}
		if err := orch.applyConfig(cfg); err != nil {
			t.Fatalf("applyConfig(re-add): %v", err)
		}
		if got := queuedBackups(orch, "plan1"); len(got) != 0 {
			t.Fatalf("expected 0 queued backups while original run is still in flight, got %d", len(got))
		}

		orch.handleCompletion(context.Background(), running, nil)
		if got := queuedBackups(orch, "plan1"); len(got) != 1 {
			t.Fatalf("expected 1 backup scheduled after original run finished, got %d", len(got))
		}
	})
}

func TestShutdownQueueTombstonesAndUnscheduledActiveOps(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}, Plans: []*v1.Plan{plan1}}
	orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

	// Create a tombstone by removing plan1 while its backup is running.
	running := queuedBackups(orch, "plan1")[0]
	orch.queue.Remove(running)
	if err := orch.applyConfig(&v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}); err != nil {
		t.Fatal(err)
	}

	// Simulate an active unscheduled RunTask token registered in cancels.
	orch.cancels.NewToken().Bind(777)

	// Call shutdownQueue with a non-cancelled ctx to exercise the cause fallback.
	orch.shutdownQueue(context.Background())

	plan1Key := managedTaskKey{taskType: tasks.TaskTypeBackup, targetID: "plan1"}
	orch.mu.Lock()
	_, drainSlotPresent := orch.schedules[plan1Key]
	orch.mu.Unlock()
	unscheduledPreserved := orch.cancels.Has(777)
	if drainSlotPresent {
		t.Fatal("expected shutdownQueue to delete drain slots")
	}
	if !unscheduledPreserved {
		t.Fatal("expected shutdownQueue to preserve active unscheduled RunTask entries")
	}
}

func TestScheduleTaskNeverScheduledInvokesCallbacks(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}})

	neverTask := &testTask{
		BaseTask: tasks.BaseTask{TaskType: "never", TaskName: "never"},
		onNext:   func(time.Time) *time.Time { return nil },
	}
	cbCh := make(chan error, 1)
	id, err := orch.ScheduleTask(neverTask, tasks.TaskPriorityDefault, func(cbErr error) { cbCh <- cbErr })
	if err != nil || id != 0 {
		t.Fatalf("ScheduleTask(never) = (%d, %v), want (0, nil)", id, err)
	}
	select {
	case cbErr := <-cbCh:
		if cbErr != nil {
			t.Fatalf("callback err = %v, want nil", cbErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for NeverScheduledTask callback")
	}
}

func TestJobHandleLess(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	job := func(name string, at time.Time) *jobHandle {
		return &jobHandle{
			ScheduledTask: tasks.ScheduledTask{
				Task:  &testTask{BaseTask: tasks.BaseTask{TaskName: name}},
				RunAt: at,
			},
		}
	}

	cases := []struct {
		name string
		a, b *jobHandle
		want bool
	}{
		{"earlier RunAt is less", job("b", t0), job("a", t0.Add(time.Second)), true},
		{"later RunAt is not less", job("a", t0.Add(time.Second)), job("b", t0), false},
		{"equal RunAt tie-breaks by name ascending", job("alpha", t0), job("beta", t0), true},
		{"equal RunAt tie-breaks by name descending", job("beta", t0), job("alpha", t0), false},
		{"nil is less than non-nil", nil, job("a", t0), true},
		{"non-nil is not less than nil", job("a", t0), nil, false},
		{"nil is not less than nil", nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.a.Less(tc.b); got != tc.want {
				t.Fatalf("Less() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpLogSubscriberReenteringOrchestratorDoesNotDeadlock(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	})

	sub := opLog.Subscribe()
	var sawRepo atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range sub.Events() {
			if r, err := orch.GetRepo(repo1.Id); err == nil && r.Id == repo1.Id {
				sawRepo.Store(true)
			}
			_ = orch.RuntimeState()
		}
	}()

	// ScheduleTask holds o.mu across OpLog.Add; the subscriber goroutine
	// re-enters Orchestrator (acquiring o.mu) and must not deadlock.
	opID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "reentry test", TaskRepo: repo1, TaskPlanID: plan1.Id},
		RunAt:    time.Now().Add(time.Hour),
		ProtoOp:  &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive)
	if err != nil || opID == 0 {
		t.Fatalf("ScheduleTask: id=%d err=%v", opID, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !sawRepo.Load() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for OpLog subscriber to re-enter Orchestrator")
		}
		time.Sleep(time.Millisecond)
	}
	opLog.Unsubscribe(sub)
	<-done
}

func TestRunLoopDeclinedRetryWrapsCallbackErrorAsCancelled(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name              string
		declineBeforeExit func(t *testing.T, orch *Orchestrator, repo1 *v1.Repo, loopCancel context.CancelFunc)
		wantOpStatus      v1.OperationStatus
	}{
		{
			name: "plan removed while task running declines retry",
			declineBeforeExit: func(t *testing.T, orch *Orchestrator, repo1 *v1.Repo, _ context.CancelFunc) {
				if err := orch.applyConfig(&v1.Config{Instance: "inst1", Repos: []*v1.Repo{repo1}}); err != nil {
					t.Errorf("applyConfig: %v", err)
				}
			},
			wantOpStatus: v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
		},
		{
			name: "orchestrator shutdown while task running declines retry",
			declineBeforeExit: func(_ *testing.T, orch *Orchestrator, _ *v1.Repo, loopCancel context.CancelFunc) {
				loopCancel()
				orch.shutdownQueue(context.Background())
			},
			wantOpStatus: v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			repo1 := makeTestRepo(t, "repo1")
			plan1 := makeTestPlan("plan1", repo1.Id)
			orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
				Instance: "inst1",
				Repos:    []*v1.Repo{repo1},
				Plans:    []*v1.Plan{plan1},
			})
			// Clear default managed tasks so runLoop only runs our test task.
			orch.queue.Reset()

			started := make(chan struct{})
			release := make(chan struct{})
			task := &tasks.GenericOneoffTask{
				BaseTask: tasks.BaseTask{
					TaskType:   tasks.TaskTypeBackup,
					TaskName:   "declined retry task",
					TaskRepo:   repo1,
					TaskPlanID: plan1.Id,
				},
				RunAt:   time.Now().Add(-time.Second),
				ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
				Do: func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
					close(started)
					<-release
					return &tasks.TaskRetryError{
						Err:     errors.New("transient hook failure"),
						Backoff: func(int) time.Duration { return time.Minute },
					}
				},
			}

			cbErrCh := make(chan error, 1)
			opID, err := orch.ScheduleTask(task, tasks.TaskPriorityInteractive, func(err error) {
				cbErrCh <- err
			})
			if err != nil || opID == 0 {
				t.Fatalf("ScheduleTask: id=%d err=%v", opID, err)
			}

			loopCtx, loopCancel := context.WithCancel(context.Background())
			loopDone := make(chan struct{})
			go func() {
				defer close(loopDone)
				orch.runLoop(loopCtx)
			}()
			t.Cleanup(func() {
				loopCancel()
				<-loopDone
			})

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for task to start")
			}

			tc.declineBeforeExit(t, orch, repo1, loopCancel)
			close(release)

			var cbErr error
			select {
			case cbErr = <-cbErrCh:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for task callback")
			}

			var retryErr *tasks.TaskRetryError
			if errors.As(cbErr, &retryErr) {
				t.Fatalf("declined retry callback must not expose TaskRetryError, got %v", cbErr)
			}
			if !errors.Is(cbErr, tasks.TaskCancelledError{}) {
				t.Fatalf("callback error = %v, want TaskCancelledError", cbErr)
			}

			stored, err := opLog.Get(opID)
			if err != nil {
				t.Fatalf("opLog.Get(%d): %v", opID, err)
			}
			if stored.Status != tc.wantOpStatus {
				t.Fatalf("stored status = %v, want %v", stored.Status, tc.wantOpStatus)
			}
		})
	}
}

func TestSchedulePendingInitializeBridgesDequeueToRunWindow(t *testing.T) {
	t.Parallel()

	pendingRepo := &v1.Repo{Id: "pending1", Uri: "/tmp/pending1", AutoInitialize: false}
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{pendingRepo},
	}
	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)

	initial := queuedInitTasks(orch, "pending1")
	if len(initial) != 1 {
		t.Fatalf("expected 1 initial managed init task, got %d", len(initial))
	}
	dequeued := initial[0]
	oldOpID := dequeued.Op.GetId()

	// Simulate runLoop dequeuing the default init task before RunTask starts.
	orch.queue.Remove(dequeued)

	// Supersede while the default init task is in the dequeue-to-run window.
	if err := orch.SchedulePendingInitialize(pendingRepo); err != nil {
		t.Fatalf("SchedulePendingInitialize: %v", err)
	}

	// Replacement task must be queued with a new op ID and updated schedule slot.
	queued := queuedInitTasks(orch, "pending1")
	if len(queued) != 1 || queued[0].Op.GetId() == oldOpID {
		t.Fatalf("expected 1 replacement init task (op != %d), got %+v", oldOpID, queued)
	}
	replacementOpID := queued[0].Op.GetId()

	// Running the dequeued superseded job must abort immediately with STATUS_SYSTEM_CANCELLED
	// and must not disturb the replacement schedule slot.
	runErr := orch.runJob(context.Background(), dequeued, true)
	if !errors.Is(runErr, tasks.TaskCancelledError{}) {
		t.Fatalf("runJob(superseded) error = %v, want TaskCancelledError", runErr)
	}
	orch.handleCompletion(context.Background(), dequeued, runErr)

	oldOp, err := opLog.Get(oldOpID)
	if err != nil {
		t.Fatalf("opLog.Get(%d): %v", oldOpID, err)
	}
	if oldOp.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("superseded op status = %v, want STATUS_SYSTEM_CANCELLED", oldOp.Status)
	}
	if !strings.Contains(oldOp.DisplayMessage, "note: task was cancelled by system") {
		t.Fatalf("superseded op DisplayMessage = %q, want system cancel note", oldOp.DisplayMessage)
	}

	after := queuedInitTasks(orch, "pending1")
	if len(after) != 1 || after[0].Op.GetId() != replacementOpID {
		t.Fatalf("expected replacement init op %d intact after superseded completion, got %+v", replacementOpID, after)
	}
}

func TestWatchConfigChangesExitsOnClosedChannel(t *testing.T) {
	t.Parallel()
	orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{Instance: "inst1", Repos: []*v1.Repo{makeTestRepo(t, "repo1")}})
	ch, done := make(chan struct{}), make(chan struct{})
	close(ch)
	go func() { defer close(done); orch.watchConfigChanges(context.Background(), ch) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchConfigChanges did not return after configCh closed")
	}
}

func TestCancelOperationAdvancesClockLastRunTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 6, 2, 10, 0, 0, 0, time.Local)
	for i, tc := range []struct {
		sched                        *v1.Schedule
		lastRun, cur, wantInit, want time.Time
		pause                        time.Duration
		status                       v1.OperationStatus
	}{
		{&v1.Schedule{Clock: v1.Schedule_CLOCK_LAST_RUN_TIME, Schedule: &v1.Schedule_Cron{Cron: "0 12 * * *"}}, base.Add(-22 * time.Hour), base, base.Add(2 * time.Hour), base.Add(26 * time.Hour), 0, v1.OperationStatus_STATUS_USER_CANCELLED},
		{&v1.Schedule{Clock: v1.Schedule_CLOCK_LAST_RUN_TIME, Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1}}, time.Time{}, base.Add(150 * time.Minute), base.Add(5 * time.Hour), base.Add(6 * time.Hour), 150 * time.Minute, v1.OperationStatus_STATUS_USER_CANCELLED},
		{&v1.Schedule{Clock: v1.Schedule_CLOCK_LAST_RUN_TIME, Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1}}, base, base.Add(30 * time.Minute), base.Add(time.Hour), base.Add(2 * time.Hour), 0, v1.OperationStatus_STATUS_SYSTEM_CANCELLED},
	} {
		r := makeTestRepo(t, "repo1")
		cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{r}, Plans: []*v1.Plan{{Id: "plan1", Repo: r.Id, Paths: []string{"/tmp/dummy"}, Schedule: tc.sched}}}
		orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)
		orch.now = func() time.Time { return tc.cur }
		var err error
		if !tc.lastRun.IsZero() {
			err = opLog.Add(&v1.Operation{InstanceId: "inst1", RepoId: r.Id, RepoGuid: r.Guid, PlanId: "plan1", Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: tc.lastRun.Add(-time.Minute).UnixMilli(), UnixTimeEndMs: tc.lastRun.UnixMilli(), Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}})
		}
		if err == nil && tc.pause > 0 {
			_, err = orch.PausePlan("plan1", tc.pause)
		} else if err == nil {
			err = orch.ScheduleDefaultTasks(cfg)
		}
		b := queuedBackups(orch, "plan1")
		if err != nil || len(b) != 1 || !b[0].RunAt.Equal(tc.wantInit) {
			t.Fatalf("case %d init = (%+v, %v), want %v", i, b, err, tc.wantInit)
		}
		err = orch.CancelOperation(b[0].Op.GetId(), tc.status)
		if after := queuedBackups(orch, "plan1"); err != nil || len(after) != 1 || !after[0].RunAt.Equal(tc.want) {
			t.Fatalf("case %d next = (%+v, %v), want %v", i, after, err, tc.want)
		}
	}
}

func TestApplyConfigGUIDChangeOnlyMigratesLegacyPlaceholder(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("legacy1"))
	legacyRepo, oldGUID, newGUID, realGUID, otherGUID := &v1.Repo{Id: "legacy1", Guid: hex.EncodeToString(sum[:]), Uri: "/tmp/legacy1", Password: "pw"}, strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("a", 64), strings.Repeat("b", 64)
	cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{{Id: "repo1", Guid: oldGUID, Uri: "/tmp/r1", Password: "pw"}, legacyRepo}}
	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)
	add := func(repoID, guid string, isInit bool) int64 {
		op := &v1.Operation{InstanceId: "inst1", RepoId: repoID, RepoGuid: guid, PlanId: "plan1", Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: 1000, UnixTimeEndMs: 2000, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}}
		if isInit {
			op.PlanId, op.Status, op.Op = tasks.PlanForSystemTasks, v1.OperationStatus_STATUS_ERROR, &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}}
		}
		_ = opLog.Add(op)
		return op.Id
	}
	want := map[int64]string{add("repo1", oldGUID, false): oldGUID, add("legacy1", legacyRepo.Guid, false): realGUID, add("legacy1", "", true): realGUID, add("legacy1", otherGUID, false): otherGUID}
	updated := proto.Clone(cfg).(*v1.Config)
	config.FindRepo(updated, "repo1").Guid, config.FindRepo(updated, "legacy1").Guid = newGUID, realGUID
	if !config.IsLegacyPlaceholderGUID(legacyRepo) || orch.applyConfig(updated) != nil {
		t.Fatal("expected legacy placeholder GUID and successful applyConfig")
	}
	for id, wantGUID := range want {
		if got, err := opLog.Get(id); err != nil || got.RepoGuid != wantGUID {
			t.Fatalf("op %d RepoGuid = %q (err=%v), want %q", id, got.GetRepoGuid(), err, wantGUID)
		}
	}
}

func TestManagedOneShotHaltedLifecycle(t *testing.T) {
	t.Parallel()

	t.Run("queued cancel halts across unrelated reload and clock jump, resumes on repo edit", func(t *testing.T) {
		t.Parallel()

		pending := &v1.Repo{Id: "pending1", Uri: "/tmp/p1", Password: "pw"}
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{makeTestRepo(t, "active1"), pending},
		}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		inits := queuedInitTasks(orch, "pending1")
		if len(inits) != 1 {
			t.Fatalf("expected 1 queued init task, got %d", len(inits))
		}
		if err := orch.CancelOperation(inits[0].Op.GetId(), v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
			t.Fatalf("CancelOperation: %v", err)
		}
		if got := len(queuedInitTasks(orch, "pending1")); got != 0 {
			t.Fatalf("expected 0 queued init tasks after cancel, got %d", got)
		}

		// Unrelated config reload and clock jump must keep the one-shot task halted.
		unrelated := proto.Clone(cfg).(*v1.Config)
		unrelated.Repos = append(unrelated.Repos, makeTestRepo(t, "active2"))
		if err := orch.applyConfig(unrelated); err != nil {
			t.Fatalf("applyConfig(unrelated): %v", err)
		}
		if err := orch.rescheduleOnClockJump(); err != nil {
			t.Fatalf("rescheduleOnClockJump: %v", err)
		}
		if got := len(queuedInitTasks(orch, "pending1")); got != 0 {
			t.Fatalf("expected halted init task to stay halted across unrelated reload/clock jump, got %d", got)
		}

		// Editing the pending repo resets halted and schedules a fresh attempt.
		edited := proto.Clone(unrelated).(*v1.Config)
		config.FindRepo(edited, "pending1").Uri = "/tmp/p2"
		if err := orch.applyConfig(edited); err != nil {
			t.Fatalf("applyConfig(edited): %v", err)
		}
		if got := len(queuedInitTasks(orch, "pending1")); got != 1 {
			t.Fatalf("expected 1 queued init task after repo edit, got %d", got)
		}
	})

	t.Run("in-flight cancel halts one-shot task without re-enqueuing", func(t *testing.T) {
		t.Parallel()

		pending := &v1.Repo{Id: "pending1", Uri: "/tmp/p1", Password: "pw"}
		cfg := &v1.Config{Instance: "inst1", Repos: []*v1.Repo{pending}}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		inits := queuedInitTasks(orch, "pending1")
		if len(inits) != 1 {
			t.Fatalf("expected 1 queued init task, got %d", len(inits))
		}
		running := inits[0]
		orch.queue.Remove(running)

		if err := orch.CancelOperation(running.Op.GetId(), v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
			t.Fatalf("CancelOperation(in-flight): %v", err)
		}
		orch.handleCompletion(context.Background(), running, tasks.TaskCancelledError{})

		if got := len(queuedInitTasks(orch, "pending1")); got != 0 {
			t.Fatalf("expected 0 queued init tasks after in-flight cancel, got %d", got)
		}
		key := managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "pending1"}
		orch.mu.Lock()
		halted := orch.schedules[key] != nil && orch.schedules[key].halted
		orch.mu.Unlock()
		if !halted {
			t.Fatal("expected managed one-shot slot to be marked halted after in-flight cancel")
		}
	})

	t.Run("SchedulePendingInitialize task preserved across unrelated reload and replaced on repo URI change", func(t *testing.T) {
		t.Parallel()

		pending := &v1.Repo{Id: "pending1", Uri: "/tmp/p1", Password: "pw"}
		cfg := &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{makeTestRepo(t, "active1"), pending},
		}
		orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

		key := managedTaskKey{taskType: tasks.TaskTypeInitialize, targetID: "pending1"}
		orch.mu.Lock()
		initialTask := orch.schedules[key].spec.Task
		orch.mu.Unlock()

		if err := orch.SchedulePendingInitialize(pending); err != nil {
			t.Fatalf("SchedulePendingInitialize: %v", err)
		}
		orch.mu.Lock()
		supersededTask := orch.schedules[key].spec.Task
		orch.mu.Unlock()
		if supersededTask == nil || supersededTask == initialTask {
			t.Fatal("expected SchedulePendingInitialize to install a superseding task")
		}
		if inits := queuedInitTasks(orch, "pending1"); len(inits) != 1 || inits[0].Task != supersededTask {
			t.Fatalf("expected 1 queued init job with superseded task, got %+v", inits)
		}

		// Unrelated config reload preserves the superseding slot.spec.Task and its queued job.
		unrelated := proto.Clone(cfg).(*v1.Config)
		unrelated.Repos = append(unrelated.Repos, makeTestRepo(t, "active2"))
		if err := orch.applyConfig(unrelated); err != nil {
			t.Fatalf("applyConfig(unrelated): %v", err)
		}
		orch.mu.Lock()
		afterUnrelatedTask := orch.schedules[key].spec.Task
		orch.mu.Unlock()
		if afterUnrelatedTask != supersededTask {
			t.Fatal("expected superseding task to be preserved across unrelated config reload")
		}
		if after := queuedInitTasks(orch, "pending1"); len(after) != 1 || after[0].Task != supersededTask {
			t.Fatalf("expected queued superseding init job preserved across unrelated reload, got %+v", after)
		}

		// Editing pending1's URI replaces the superseding task with a fresh config-derived task.
		edited := proto.Clone(unrelated).(*v1.Config)
		config.FindRepo(edited, "pending1").Uri = "/tmp/p2"
		if err := orch.applyConfig(edited); err != nil {
			t.Fatalf("applyConfig(edited): %v", err)
		}
		orch.mu.Lock()
		afterEditTask := orch.schedules[key].spec.Task
		orch.mu.Unlock()
		if afterEditTask == nil || afterEditTask == supersededTask {
			t.Fatal("expected superseding task to be replaced after pending repo URI change")
		}
		if after := queuedInitTasks(orch, "pending1"); len(after) != 1 || after[0].Task != afterEditTask {
			t.Fatalf("expected 1 queued init job with replacement task after URI change, got %+v", after)
		}
	})
}
