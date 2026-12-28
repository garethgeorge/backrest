package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func TestExecutorRunUnpersistedOpAssignsIDAndDoesNotLeakZeroKey(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
		Instance: "test-instance",
		Repos:    []*v1.Repo{repo1},
	})
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })
	orch.logStore = ls

	started := make(chan int64, 1)
	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "unpersisted op task",
			TaskRepo:   repo1,
			TaskPlanID: "plan1",
		},
		Do: func(ctx context.Context, st tasks.ScheduledTask, _ tasks.TaskRunner) error {
			started <- st.Op.GetId()
			<-ctx.Done()
			return ctx.Err()
		},
	}

	op := &v1.Operation{
		InstanceId: "test-instance",
		RepoId:     repo1.Id,
		RepoGuid:   repo1.Guid,
		PlanId:     "plan1",
		Op:         &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}

	runDone := make(chan error, 1)
	go func() {
		runDone <- orch.RunTask(context.Background(), tasks.ScheduledTask{
			Task:  task,
			RunAt: time.Now(),
			Op:    op,
		})
	}()

	var assignedID int64
	select {
	case assignedID = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task to start")
	}
	if assignedID == 0 {
		t.Fatal("expected op.Id to be assigned before Task.Run started")
	}

	orch.schedMu.Lock()
	_, hasZero := orch.activeOps[0]
	_, hasAssigned := orch.activeOps[assignedID]
	orch.schedMu.Unlock()
	if hasZero {
		t.Fatal("activeOps map leaked key 0")
	}
	if !hasAssigned {
		t.Fatalf("activeOps map missing assigned op ID %d", assignedID)
	}

	// Live log must be associated with the persisted op ID, not 0.
	var logParentID int64
	if err := ls.SelectAll(func(id string, parentID int64) {
		if id == op.Logref {
			logParentID = parentID
		}
	}); err != nil {
		t.Fatalf("SelectAll: %v", err)
	}
	if logParentID != assignedID {
		t.Fatalf("logstore parentID = %d, want %d", logParentID, assignedID)
	}

	if err := orch.CancelOperation(assignedID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunTask error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunTask to finish")
	}

	orch.schedMu.Lock()
	_, stillActive := orch.activeOps[assignedID]
	orch.schedMu.Unlock()
	if stillActive {
		t.Fatalf("expected activeOps[%d] to be cleaned up after unscheduled RunTask", assignedID)
	}

	stored, err := opLog.Get(assignedID)
	if err != nil {
		t.Fatalf("opLog.Get(%d): %v", assignedID, err)
	}
	if stored.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Fatalf("stored status = %v, want STATUS_USER_CANCELLED", stored.Status)
	}
}

func TestExecutorCancelRunningVsParentCtxShutdown(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		cancelViaUser  bool
		wantStatus     v1.OperationStatus
		wantNoteSubstr string
	}{
		{
			name:           "CancelOperation records user cancellation",
			cancelViaUser:  true,
			wantStatus:     v1.OperationStatus_STATUS_USER_CANCELLED,
			wantNoteSubstr: "note: task was cancelled by user request",
		},
		{
			name:           "parentCtx cancellation records error and shutdown note",
			cancelViaUser:  false,
			wantStatus:     v1.OperationStatus_STATUS_ERROR,
			wantNoteSubstr: "note: task was interrupted by context cancellation or instance shutdown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			repo1 := makeTestRepo(t, "repo1")
			orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
				Instance: "test-instance",
				Repos:    []*v1.Repo{repo1},
			})

			started := make(chan struct{})
			task := &tasks.GenericOneoffTask{
				BaseTask: tasks.BaseTask{
					TaskType:   tasks.TaskTypeBackup,
					TaskName:   tc.name,
					TaskRepo:   repo1,
					TaskPlanID: "plan1",
				},
				RunAt:   time.Now(),
				ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
				Do: func(ctx context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
					close(started)
					<-ctx.Done()
					return ctx.Err()
				},
			}

			st, err := orch.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, time.Now())
			if err != nil {
				t.Fatalf("CreateUnscheduledTask: %v", err)
			}

			parentCtx, parentCancel := context.WithCancel(context.Background())
			defer parentCancel()

			runDone := make(chan error, 1)
			go func() { runDone <- orch.RunTask(parentCtx, st) }()

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for task start")
			}

			if tc.cancelViaUser {
				if err := orch.CancelOperation(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
					t.Fatalf("CancelOperation: %v", err)
				}
			} else {
				parentCancel()
			}

			select {
			case err := <-runDone:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("RunTask error = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for task completion")
			}

			stored, err := opLog.Get(st.Op.Id)
			if err != nil {
				t.Fatalf("opLog.Get: %v", err)
			}
			if stored.Status != tc.wantStatus {
				t.Fatalf("status = %v, want %v", stored.Status, tc.wantStatus)
			}
			if !strings.Contains(stored.DisplayMessage, tc.wantNoteSubstr) {
				t.Fatalf("DisplayMessage = %q, want substring %q", stored.DisplayMessage, tc.wantNoteSubstr)
			}
		})
	}
}

func TestExecutorCancelSuppressesTaskRetryError(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
		Instance: "test-instance",
		Repos:    []*v1.Repo{repo1},
	})
	started := make(chan struct{})
	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "cancelled retry task",
			TaskRepo:   repo1,
			TaskPlanID: "plan1",
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(ctx context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			close(started)
			<-ctx.Done()
			return &tasks.TaskRetryError{
				Err:     ctx.Err(),
				Backoff: func(int) time.Duration { return time.Minute },
			}
		},
	}

	st, err := orch.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, time.Now())
	if err != nil {
		t.Fatalf("CreateUnscheduledTask: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- orch.RunTask(context.Background(), st)
	}()

	<-started
	if err := orch.CancelOperation(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	runErr := <-done
	var retryErr *tasks.TaskRetryError
	if errors.As(runErr, &retryErr) {
		t.Fatalf("expected TaskRetryError to be suppressed after cancel, got %v", runErr)
	}
	if !errors.Is(runErr, tasks.TaskCancelledError{}) {
		t.Fatalf("RunTask error = %v, want TaskCancelledError", runErr)
	}

	stored, err := opLog.Get(st.Op.Id)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if stored.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Fatalf("status = %v, want STATUS_USER_CANCELLED", stored.Status)
	}
	if !strings.Contains(stored.DisplayMessage, "note: task was cancelled by user request") {
		t.Fatalf("DisplayMessage = %q, want user cancellation note", stored.DisplayMessage)
	}
}

func TestExecutorCurTimeInjectionAndNilGuards(t *testing.T) {
	t.Parallel()

	var clockMu sync.Mutex
	cur := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return cur
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		cur = next
		clockMu.Unlock()
	}

	repo1 := makeTestRepo(t, "repo1")
	orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
		Instance: "test-instance",
		Repos:    []*v1.Repo{repo1},
	})
	orch.now = getNow

	startTime := cur
	endTime := cur.Add(45 * time.Second)
	cancelTime := cur.Add(2 * time.Minute)

	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "timed task",
			TaskRepo:   repo1,
			TaskPlanID: "plan1",
		},
		RunAt:   startTime,
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(_ context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			setNow(endTime)
			return nil
		},
	}

	st, err := orch.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, startTime)
	if err != nil {
		t.Fatalf("CreateUnscheduledTask: %v", err)
	}
	if err := orch.RunTask(context.Background(), st); err != nil {
		t.Fatalf("RunTask: %v", err)
	}

	stored, err := opLog.Get(st.Op.Id)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if stored.UnixTimeStartMs != startTime.UnixMilli() {
		t.Fatalf("UnixTimeStartMs = %d, want %d", stored.UnixTimeStartMs, startTime.UnixMilli())
	}
	if stored.UnixTimeEndMs != endTime.UnixMilli() {
		t.Fatalf("UnixTimeEndMs = %d, want %d", stored.UnixTimeEndMs, endTime.UnixMilli())
	}

	// Verify cancelOp also uses injected curTime.
	setNow(cancelTime)
	op2 := &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          repo1.Id,
		RepoGuid:        repo1.Guid,
		PlanId:          "plan1",
		Status:          v1.OperationStatus_STATUS_PENDING,
		UnixTimeStartMs: startTime.UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if err := opLog.Add(op2); err != nil {
		t.Fatalf("opLog.Add: %v", err)
	}
	if err := orch.cancelOp(op2, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, errors.New("plan deleted")); err != nil {
		t.Fatalf("cancelOp: %v", err)
	}
	stored2, err := opLog.Get(op2.Id)
	if err != nil {
		t.Fatalf("opLog.Get(op2): %v", err)
	}
	if stored2.UnixTimeEndMs != cancelTime.UnixMilli() {
		t.Fatalf("cancelOp UnixTimeEndMs = %d, want %d", stored2.UnixTimeEndMs, cancelTime.UnixMilli())
	}
	if stored2.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("cancelOp status = %v, want STATUS_SYSTEM_CANCELLED", stored2.Status)
	}
	if !strings.Contains(stored2.DisplayMessage, "plan deleted") {
		t.Fatalf("cancelOp DisplayMessage = %q, want 'plan deleted'", stored2.DisplayMessage)
	}

	// Verify zero-value Orchestrator (nil OpLog, nil logStore, nil activeOps) does not panic.
	bare := &Orchestrator{}
	if err := bare.RunTask(context.Background(), tasks.ScheduledTask{
		Task: &tasks.GenericOneoffTask{
			BaseTask: tasks.BaseTask{TaskType: "noop", TaskName: "noop"},
			Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
		},
		RunAt: time.Now(),
		Op:    &v1.Operation{Id: 42, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
	}); err != nil {
		t.Fatalf("bare Orchestrator RunTask error = %v", err)
	}
}
