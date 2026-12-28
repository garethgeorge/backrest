package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

func newTestOrchestratorWithOpLog(t *testing.T, cfg *v1.Config) (*Orchestrator, *config.ConfigManager, *oplog.OpLog) {
	t.Helper()

	cfg.Version = migrations.CurrentVersion
	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: cfg,
		},
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	orch, err := NewOrchestrator("", cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	return orch, cfgMgr, opLog
}

func makeTestRepo(t *testing.T, id string) *v1.Repo {
	t.Helper()
	return &v1.Repo{
		Id:       id,
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      t.TempDir(),
		Password: "test",
		CheckPolicy: &v1.CheckPolicy{
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24},
			},
		},
		PrunePolicy: &v1.PrunePolicy{
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24},
			},
		},
		ForgetPolicy: &v1.ForgetPolicy{
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24},
			},
			Retention: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
			},
		},
	}
}

func makeTestPlan(id, repoID string) *v1.Plan {
	return &v1.Plan{
		Id:    id,
		Repo:  repoID,
		Paths: []string{"/tmp/dummy"},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24},
		},
	}
}

func scheduleBlockingTask(t *testing.T, orch *Orchestrator, repo *v1.Repo) (started <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})

	blocker := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   "blocker",
			TaskName:   "blocking test task",
			TaskRepo:   repo,
			TaskPlanID: tasks.PlanForSystemTasks,
		},
		RunAt: time.Now().Add(-time.Second),
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			close(startedCh)
			select {
			case <-releaseCh:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	if _, err := orch.ScheduleTask(blocker, tasks.TaskPriorityInteractive+100); err != nil {
		t.Fatalf("ScheduleTask(blocker): %v", err)
	}
	return startedCh, releaseCh
}

func TestQueuedOneoffTasksSurviveClockJumpAndConfigChange(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan2 := makeTestPlan("plan2", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1, plan2},
	}

	orch, cfgMgr, opLog := newTestOrchestratorWithOpLog(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	started, release := scheduleBlockingTask(t, orch, repo1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	var ranBackup, ranForget, ranIndex, ranRestore atomic.Bool
	backupCb := make(chan error, 1)
	forgetCb := make(chan error, 1)
	indexCb := make(chan error, 1)
	restoreCb := make(chan error, 1)

	backupTask := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "oneoff backup plan1",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			ranBackup.Store(true)
			return nil
		},
	}
	backupOpID, err := orch.ScheduleTask(backupTask, tasks.TaskPriorityInteractive, func(err error) { backupCb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(backup): %v", err)
	}

	// Non-interactive follow-up forget task (mirrors BackupTask scheduling forget).
	forgetTask := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeForget,
			TaskName:   "followup forget plan1",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}},
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			ranForget.Store(true)
			return nil
		},
	}
	forgetOpID, err := orch.ScheduleTask(forgetTask, tasks.TaskPriorityForget, func(err error) { forgetCb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(forget): %v", err)
	}

	// Non-interactive follow-up index_snapshots task with Op == nil.
	indexTask := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType: tasks.TaskTypeIndexSnapshots,
			TaskName: "followup index snapshots",
			TaskRepo: repo1,
		},
		RunAt: time.Now(),
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			ranIndex.Store(true)
			return nil
		},
	}
	if _, err := orch.ScheduleTask(indexTask, tasks.TaskPriorityIndexSnapshots, func(err error) { indexCb <- err }); err != nil {
		t.Fatalf("ScheduleTask(index): %v", err)
	}

	// Restore targeting an unassociated/historical plan while repo1 still exists.
	restoreTask := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeRestore,
			TaskName:   "oneoff restore",
			TaskRepo:   repo1,
			TaskPlanID: tasks.PlanForUnassociatedOperations,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationRestore{OperationRestore: &v1.OperationRestore{}}},
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			ranRestore.Store(true)
			return nil
		},
	}
	if _, err := orch.ScheduleTask(restoreTask, tasks.TaskPriorityInteractive, func(err error) { restoreCb <- err }); err != nil {
		t.Fatalf("ScheduleTask(restore): %v", err)
	}

	// Trigger a clock jump reschedule while all 4 one-off tasks are queued.
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}

	// Also apply a config change that keeps repo1 and plan1 (removes plan2).
	newCfg := proto.Clone(cfg).(*v1.Config)
	newCfg.Plans = []*v1.Plan{plan1}
	newCfg.Modno++
	if err := cfgMgr.Update(newCfg); err != nil {
		t.Fatalf("cfgMgr.Update: %v", err)
	}
	if err := orch.applyConfig(newCfg); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}

	// Verify no duplicate default tasks exist in the queue and one-off ops remain pending.
	queued := orch.taskQueue.GetAll()
	defaultCount := 0
	for _, c := range queued {
		if c.isDefault {
			defaultCount++
		}
	}
	// Expect: collect_garbage + 1 backup (plan1) + prune + check + scheduled_forget = 5 default tasks.
	if defaultCount != 5 {
		t.Fatalf("expected 5 default tasks after reset, got %d", defaultCount)
	}
	for _, id := range []int64{backupOpID, forgetOpID} {
		op, err := opLog.Get(id)
		if err != nil {
			t.Fatalf("opLog.Get(%d): %v", id, err)
		}
		if op.Status != v1.OperationStatus_STATUS_PENDING {
			t.Fatalf("expected op %d to remain STATUS_PENDING, got %v", id, op.Status)
		}
	}

	// Release blocker and ensure all 4 one-off tasks execute and fire callbacks.
	close(release)

	for name, ch := range map[string]chan error{
		"backup":  backupCb,
		"forget":  forgetCb,
		"index":   indexCb,
		"restore": restoreCb,
	} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("%s callback returned unexpected error: %v", name, err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s callback", name)
		}
	}

	if !ranBackup.Load() || !ranForget.Load() || !ranIndex.Load() || !ranRestore.Load() {
		t.Fatalf("expected all oneoff tasks to run: backup=%v forget=%v index=%v restore=%v",
			ranBackup.Load(), ranForget.Load(), ranIndex.Load(), ranRestore.Load())
	}
}

func TestQueuedOneoffTaskCancelledWhenTargetPlanOrRepoRemoved(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	repo2 := makeTestRepo(t, "repo2")
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan2 := makeTestPlan("plan2", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{plan1, plan2},
	}

	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	started, release := scheduleBlockingTask(t, orch, repo1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		orch.Run(ctx)
	}()
	t.Cleanup(func() {
		close(release)
		cancel()
		<-done
	})

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	backupPlan1Cb := make(chan error, 1)
	backupPlan2Cb := make(chan error, 1)
	restoreRepo1Cb := make(chan error, 1)
	forgetSnapRepo1Cb := make(chan error, 1)

	backupPlan1OpID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "backup plan1",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do:      func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive, func(err error) {
		// Verify invoking orchestrator methods inside the callback cannot deadlock.
		_ = orch.Config()
		backupPlan1Cb <- err
	})
	if err != nil {
		t.Fatalf("ScheduleTask(backup plan1): %v", err)
	}

	backupPlan2OpID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "backup plan2",
			TaskRepo:   repo1,
			TaskPlanID: plan2.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do:      func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive, func(err error) { backupPlan2Cb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(backup plan2): %v", err)
	}

	// Restore and forget_snapshot for plan1 should survive plan1 removal (snapshot lives in repo1)
	// and only be cancelled when repo1 itself is removed.
	restoreOpID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeRestore,
			TaskName:   "restore from plan1",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationRestore{OperationRestore: &v1.OperationRestore{}}},
		Do:      func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive, func(err error) { restoreRepo1Cb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(restore): %v", err)
	}

	forgetSnapOpID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeForgetSnapshot,
			TaskName:   "forget snapshot from plan1",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}}},
		Do:      func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive, func(err error) { forgetSnapRepo1Cb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(forget_snapshot): %v", err)
	}

	// Step 1: Delete plan1 and retarget plan2 to repo2.
	retargetedPlan2 := proto.Clone(plan2).(*v1.Plan)
	retargetedPlan2.Repo = repo2.Id
	cfgNoPlan1 := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1, repo2},
		Plans:    []*v1.Plan{retargetedPlan2},
	}
	if err := orch.applyConfig(cfgNoPlan1); err != nil {
		t.Fatalf("applyConfig(cfgNoPlan1): %v", err)
	}

	for _, tc := range []struct {
		name string
		ch   chan error
		opID int64
	}{
		{"deleted plan1 backup", backupPlan1Cb, backupPlan1OpID},
		{"retargeted plan2 backup", backupPlan2Cb, backupPlan2OpID},
	} {
		select {
		case err := <-tc.ch:
			if !errors.Is(err, tasks.TaskCancelledError{}) || !errors.Is(err, ErrPlanNotFound) {
				t.Fatalf("%s: expected TaskCancelledError wrapping ErrPlanNotFound, got %v", tc.name, err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s callback", tc.name)
		}
		op, err := opLog.Get(tc.opID)
		if err != nil {
			t.Fatalf("opLog.Get(%d): %v", tc.opID, err)
		}
		if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			t.Fatalf("%s: expected STATUS_SYSTEM_CANCELLED, got %v", tc.name, op.Status)
		}
	}

	// Restore and forget_snapshot for repo1 should still be queued and pending.
	select {
	case err := <-restoreRepo1Cb:
		t.Fatalf("expected restore to survive plan1 deletion, got callback %v", err)
	case err := <-forgetSnapRepo1Cb:
		t.Fatalf("expected forget_snapshot to survive plan1 deletion, got callback %v", err)
	case <-time.After(30 * time.Millisecond):
	}

	// Step 2: Replace repo1 with a different GUID -> restore & forget_snapshot must be cancelled.
	repo1NewGUID := makeTestRepo(t, "repo1")
	cfgReplacedRepo := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1NewGUID, repo2},
		Plans:    []*v1.Plan{retargetedPlan2},
	}
	if err := orch.applyConfig(cfgReplacedRepo); err != nil {
		t.Fatalf("applyConfig(cfgReplacedRepo): %v", err)
	}

	for _, tc := range []struct {
		name string
		ch   chan error
		opID int64
	}{
		{"restore", restoreRepo1Cb, restoreOpID},
		{"forget_snapshot", forgetSnapRepo1Cb, forgetSnapOpID},
	} {
		select {
		case err := <-tc.ch:
			if !errors.Is(err, tasks.TaskCancelledError{}) || !errors.Is(err, ErrRepoNotFound) {
				t.Fatalf("%s: expected TaskCancelledError wrapping ErrRepoNotFound, got %v", tc.name, err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s callback", tc.name)
		}
		op, err := opLog.Get(tc.opID)
		if err != nil {
			t.Fatalf("opLog.Get(%d): %v", tc.opID, err)
		}
		if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			t.Fatalf("%s: expected STATUS_SYSTEM_CANCELLED, got %v", tc.name, op.Status)
		}
	}
}

func TestQueuedTaskCancelledViaCancelOperationAndShutdown(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, opLog := newTestOrchestratorWithOpLog(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	started, release := scheduleBlockingTask(t, orch, repo1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		orch.Run(ctx)
	}()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	cancelCb := make(chan error, 1)
	shutdownCb := make(chan error, 1)

	cancelOpID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "cancelled queued backup",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do:      func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive, func(err error) { cancelCb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(cancel target): %v", err)
	}

	shutdownOpID, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "shutdown queued backup",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do:      func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive, func(err error) { shutdownCb <- err })
	if err != nil {
		t.Fatalf("ScheduleTask(shutdown target): %v", err)
	}

	// User-cancel the first queued backup while it is still queued.
	if err := orch.CancelOperation(cancelOpID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	select {
	case err := <-cancelCb:
		if !errors.Is(err, tasks.TaskCancelledError{}) {
			t.Fatalf("expected TaskCancelledError, got %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for user-cancelled queued task callback")
	}

	op, err := opLog.Get(cancelOpID)
	if err != nil {
		t.Fatalf("opLog.Get(%d): %v", cancelOpID, err)
	}
	if op.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Fatalf("expected STATUS_USER_CANCELLED, got %v", op.Status)
	}

	// Also verify cancelling a queued default scheduled task preserves its default flag across resets.
	var defaultBackupOpID int64
	for _, c := range orch.taskQueue.GetAll() {
		if c.isDefault && c.Task.Type() == tasks.TaskTypeBackup && c.Op != nil {
			defaultBackupOpID = c.Op.GetId()
			break
		}
	}
	if defaultBackupOpID == 0 {
		t.Fatalf("expected a queued default backup task")
	}
	if err := orch.CancelOperation(defaultBackupOpID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation(default): %v", err)
	}
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}
	defaultBackups := 0
	for _, c := range orch.taskQueue.GetAll() {
		if c.Task.Type() == tasks.TaskTypeBackup && c.isDefault {
			defaultBackups++
		}
	}
	if defaultBackups != 1 {
		t.Fatalf("expected 1 default backup after cancel+reset, got %d", defaultBackups)
	}

	// Shut down orchestrator while shutdownOpID is still queued behind blocker.
	cancel()
	close(release)
	<-done

	select {
	case err := <-shutdownCb:
		if !errors.Is(err, tasks.TaskCancelledError{}) || !errors.Is(err, ErrOrchestratorStopped) {
			t.Fatalf("expected TaskCancelledError wrapping ErrOrchestratorStopped, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for shutdown callback")
	}

	shutdownOp, err := opLog.Get(shutdownOpID)
	if err != nil {
		t.Fatalf("opLog.Get(%d): %v", shutdownOpID, err)
	}
	if shutdownOp.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("expected STATUS_SYSTEM_CANCELLED, got %v", shutdownOp.Status)
	}

	// Scheduling after shutdown must fail immediately rather than enqueueing an orphaned task.
	if _, err := orch.ScheduleTask(&tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "post-shutdown", TaskRepo: repo1, TaskPlanID: plan1.Id},
		RunAt:    time.Now(),
		Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
	}, tasks.TaskPriorityInteractive); !errors.Is(err, ErrOrchestratorStopped) {
		t.Fatalf("expected ErrOrchestratorStopped after shutdown, got %v", err)
	}
}

func TestRetriedOneoffTaskSurvivesClockJump(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	var attempts atomic.Int32
	firstAttemptWaiting := make(chan struct{})
	cb := make(chan error, 1)

	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "retried oneoff backup",
			TaskRepo:   repo1,
			TaskPlanID: plan1.Id,
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			n := attempts.Add(1)
			if n == 1 {
				close(firstAttemptWaiting)
				return &tasks.TaskRetryError{
					Err:     fmt.Errorf("transient error"),
					Backoff: func(int) time.Duration { return 80 * time.Millisecond },
				}
			}
			return nil
		},
	}

	if _, err := orch.ScheduleTask(task, tasks.TaskPriorityInteractive, func(err error) { cb <- err }); err != nil {
		t.Fatalf("ScheduleTask: %v", err)
	}

	select {
	case <-firstAttemptWaiting:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for first attempt")
	}

	// Trigger a clock jump right around retry enqueueing/backoff.
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}

	select {
	case err := <-cb:
		if err != nil {
			t.Fatalf("expected retry to succeed, got %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for retried task callback")
	}

	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 2 attempts, got %d", got)
	}
}

func TestBuiltinOneoffTasksPreservedAcrossScheduleDefaultTasks(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)
	now := time.Now().Add(time.Hour) // Keep in future so nothing runs without Run().
	snapID := strings.Repeat("a", 64)

	// Schedule one instance of every one-off/interactive/follow-up task type.
	tasksToPreserve := []struct {
		name     string
		task     tasks.Task
		priority int
	}{
		{"oneoff_backup", tasks.NewOneoffBackupTask(repo1, plan1, now, false), tasks.TaskPriorityInteractive},
		{"oneoff_forget", tasks.NewOneoffForgetTask(repo1, plan1.Id, 0, now), tasks.TaskPriorityInteractive + tasks.TaskPriorityForget},
		{"oneoff_forget_snapshot", tasks.NewOneoffForgetSnapshotTask(repo1, tasks.PlanForUnassociatedOperations, 0, now, snapID), tasks.TaskPriorityInteractive + tasks.TaskPriorityForget},
		{"oneoff_restore", tasks.NewOneoffRestoreTask(repo1, tasks.PlanForUnassociatedOperations, 0, now, snapID, "/", "/tmp/restore"), tasks.TaskPriorityInteractive},
		{"oneoff_index", tasks.NewOneoffIndexSnapshotsTask(repo1, now), tasks.TaskPriorityIndexSnapshots},
		{"force_check", tasks.NewCheckTask(repo1, tasks.PlanForSystemTasks, true), tasks.TaskPriorityInteractive},
		{"force_prune", tasks.NewPruneTask(repo1, tasks.PlanForSystemTasks, true), tasks.TaskPriorityInteractive | tasks.TaskPriorityPrune},
		{"force_forget", tasks.NewScheduledForgetTask(repo1, tasks.PlanForSystemTasks, true), tasks.TaskPriorityInteractive | tasks.TaskPriorityForget},
		{"force_stats", tasks.NewStatsTask(repo1, tasks.PlanForSystemTasks, true), tasks.TaskPriorityInteractive | tasks.TaskPriorityStats},
		{"followup_stats", tasks.NewStatsTask(repo1, tasks.PlanForSystemTasks, false), tasks.TaskPriorityStats},
		{"oneoff_unlock", tasks.NewOneoffUnlockTask(repo1, now), tasks.TaskPriorityUnlock},
		{"oneoff_initialize", tasks.NewOneoffInitializeTask(repo1, now), tasks.TaskPriorityInteractive},
	}

	var cbCount atomic.Int32
	for _, tc := range tasksToPreserve {
		if _, err := orch.ScheduleTask(tc.task, tc.priority, func(error) {
			cbCount.Add(1)
		}); err != nil {
			t.Fatalf("ScheduleTask(%s): %v", tc.name, err)
		}
	}

	// Reset with same config (clock jump / unrelated config change): all must remain queued.
	if err := orch.ScheduleDefaultTasks(cfg); err != nil {
		t.Fatalf("ScheduleDefaultTasks(same): %v", err)
	}
	if cbCount.Load() != 0 {
		t.Fatalf("expected 0 callbacks fired when repo/plan still exist, got %d", cbCount.Load())
	}

	// Verify all preserved non-default tasks are still present in taskQueue.
	nonDefault := 0
	for _, c := range orch.taskQueue.GetAll() {
		if !c.isDefault {
			nonDefault++
		}
	}
	if nonDefault != len(tasksToPreserve) {
		t.Fatalf("expected %d preserved non-default tasks, got %d", len(tasksToPreserve), nonDefault)
	}

	// Delete plan1: oneoff_backup and oneoff_forget must be cancelled (2 callbacks);
	// repo-level tasks, restore, and forget_snapshot remain.
	cfgNoPlan := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}
	if err := orch.applyConfig(cfgNoPlan); err != nil {
		t.Fatalf("applyConfig(cfgNoPlan): %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for cbCount.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if cbCount.Load() != 2 {
		t.Fatalf("expected 2 callbacks fired after removing plan1, got %d", cbCount.Load())
	}

	// Delete repo1: remaining 8 tasks must all be cancelled.
	cfgNoRepo := &v1.Config{
		Instance: "inst1",
	}
	if err := orch.applyConfig(cfgNoRepo); err != nil {
		t.Fatalf("applyConfig(cfgNoRepo): %v", err)
	}

	deadline = time.Now().Add(2 * time.Second)
	for int(cbCount.Load()) < len(tasksToPreserve) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if int(cbCount.Load()) != len(tasksToPreserve) {
		t.Fatalf("expected all %d callbacks fired after removing repo1, got %d", len(tasksToPreserve), cbCount.Load())
	}
}

