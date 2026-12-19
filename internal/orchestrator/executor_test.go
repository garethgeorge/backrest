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
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func newTestExecutor(t *testing.T, withLogStore bool, curTime func() time.Time) (*taskExecutor, *oplog.OpLog, *logstore.LogStore) {
	t.Helper()
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	var ls *logstore.LogStore
	if withLogStore {
		ls, err = logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewLogStore: %v", err)
		}
		t.Cleanup(func() { _ = ls.Close() })
	}
	stubOrch := &Orchestrator{OpLog: opLog, logStore: ls}
	exec := newTaskExecutor(
		opLog,
		ls,
		func() string { return "test-instance" },
		func(task tasks.Task, op *v1.Operation) tasks.TaskRunner {
			return newTaskRunnerImpl(stubOrch, task, op)
		},
		curTime,
	)
	return exec, opLog, ls
}

func TestExecutorRunUnpersistedOpAssignsIDAndDoesNotLeakZeroKey(t *testing.T) {
	t.Parallel()

	exec, opLog, ls := newTestExecutor(t, true, nil)

	started := make(chan int64, 1)
	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "unpersisted op task",
			TaskRepo:   &v1.Repo{Id: "repo1", Guid: "guid1"},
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
		RepoId:     "repo1",
		RepoGuid:   "guid1",
		PlanId:     "plan1",
		Op:         &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if op.Id != 0 {
		t.Fatalf("expected initial op.Id == 0, got %d", op.Id)
	}

	runDone := make(chan error, 1)
	go func() {
		runDone <- exec.Run(context.Background(), tasks.ScheduledTask{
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

	exec.cancelMu.Lock()
	_, hasZero := exec.cancels[0]
	_, hasAssigned := exec.cancels[assignedID]
	exec.cancelMu.Unlock()
	if hasZero {
		t.Fatal("cancels map leaked key 0")
	}
	if !hasAssigned {
		t.Fatalf("cancels map missing assigned op ID %d", assignedID)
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

	if !exec.CancelRunning(assignedID, v1.OperationStatus_STATUS_USER_CANCELLED) {
		t.Fatalf("CancelRunning(%d) = false, want true", assignedID)
	}

	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Run to finish")
	}

	exec.cancelMu.Lock()
	cancelsLen := len(exec.cancels)
	pendingLen := len(exec.pendingCancels)
	exec.cancelMu.Unlock()
	if cancelsLen != 0 || pendingLen != 0 {
		t.Fatalf("expected empty cancel maps after Run, got cancels=%d pending=%d", cancelsLen, pendingLen)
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
			name:           "CancelRunning records user cancellation",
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

			exec, opLog, _ := newTestExecutor(t, false, nil)
			started := make(chan struct{})
			task := &tasks.GenericOneoffTask{
				BaseTask: tasks.BaseTask{
					TaskType:   tasks.TaskTypeBackup,
					TaskName:   tc.name,
					TaskRepo:   &v1.Repo{Id: "repo1", Guid: "guid1"},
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

			st, err := exec.CreateScheduledTask(task, time.Now())
			if err != nil {
				t.Fatalf("CreateScheduledTask: %v", err)
			}

			parentCtx, parentCancel := context.WithCancel(context.Background())
			defer parentCancel()

			runDone := make(chan error, 1)
			go func() { runDone <- exec.Run(parentCtx, st) }()

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for task start")
			}

			if tc.cancelViaUser {
				if !exec.CancelRunning(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED) {
					t.Fatal("CancelRunning returned false")
				}
			} else {
				parentCancel()
			}

			select {
			case err := <-runDone:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Run error = %v, want context.Canceled", err)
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

func TestExecutorPendingCancelWindowBeforeRun(t *testing.T) {
	t.Parallel()

	exec, opLog, _ := newTestExecutor(t, false, nil)

	var observedCtxErr error
	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "pre-cancelled task",
			TaskRepo:   &v1.Repo{Id: "repo1", Guid: "guid1"},
			TaskPlanID: "plan1",
		},
		RunAt:   time.Now(),
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(ctx context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			observedCtxErr = ctx.Err()
			return ctx.Err()
		},
	}

	st, err := exec.CreateScheduledTask(task, time.Now())
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}

	// Simulate cancellation arriving after dequeue and before Run registers cancels[op.Id].
	exec.CancelInFlight(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED)

	// CancelRunning for an unrelated/unknown op must not leak into pendingCancels.
	if exec.CancelRunning(999999, v1.OperationStatus_STATUS_USER_CANCELLED) {
		t.Fatal("CancelRunning(unknown) = true, want false")
	}

	err = exec.Run(context.Background(), st)
	if !errors.Is(err, tasks.TaskCancelledError{}) {
		t.Fatalf("Run error = %v, want TaskCancelledError", err)
	}
	if observedCtxErr != nil {
		t.Fatalf("expected pre-cancelled task body not to execute, got ctx.Err()=%v", observedCtxErr)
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

	exec.cancelMu.Lock()
	cancelsLen := len(exec.cancels)
	pendingLen := len(exec.pendingCancels)
	exec.cancelMu.Unlock()
	if cancelsLen != 0 || pendingLen != 0 {
		t.Fatalf("expected empty cancel maps after Run, got cancels=%d pending=%d", cancelsLen, pendingLen)
	}
}

func TestExecutorCancelSuppressesTaskRetryError(t *testing.T) {
	t.Parallel()

	exec, opLog, _ := newTestExecutor(t, false, nil)
	started := make(chan struct{})
	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "cancelled retry task",
			TaskRepo:   &v1.Repo{Id: "repo1", Guid: "guid1"},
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

	st, err := exec.CreateScheduledTask(task, time.Now())
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- exec.Run(context.Background(), st)
	}()

	<-started
	if !exec.CancelRunning(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED) {
		t.Fatal("CancelRunning returned false for running task")
	}

	runErr := <-done
	var retryErr *tasks.TaskRetryError
	if errors.As(runErr, &retryErr) {
		t.Fatalf("expected TaskRetryError to be suppressed after cancel, got %v", runErr)
	}
	if !errors.Is(runErr, tasks.TaskCancelledError{}) {
		t.Fatalf("Run error = %v, want TaskCancelledError", runErr)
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

	exec, opLog, _ := newTestExecutor(t, false, getNow)

	startTime := cur
	endTime := cur.Add(45 * time.Second)
	cancelTime := cur.Add(2 * time.Minute)

	task := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeBackup,
			TaskName:   "timed task",
			TaskRepo:   &v1.Repo{Id: "repo1", Guid: "guid1"},
			TaskPlanID: "plan1",
		},
		RunAt:   startTime,
		ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		Do: func(_ context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
			setNow(endTime)
			return nil
		},
	}

	st, err := exec.CreateScheduledTask(task, startTime)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	if err := exec.Run(context.Background(), st); err != nil {
		t.Fatalf("Run: %v", err)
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

	// Verify CancelOp also uses injected curTime.
	setNow(cancelTime)
	op2 := &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          "repo1",
		RepoGuid:        "guid1",
		PlanId:          "plan1",
		Status:          v1.OperationStatus_STATUS_PENDING,
		UnixTimeStartMs: startTime.UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if err := opLog.Add(op2); err != nil {
		t.Fatalf("opLog.Add: %v", err)
	}
	if err := exec.CancelOp(op2, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, errors.New("plan deleted")); err != nil {
		t.Fatalf("CancelOp: %v", err)
	}
	stored2, err := opLog.Get(op2.Id)
	if err != nil {
		t.Fatalf("opLog.Get(op2): %v", err)
	}
	if stored2.UnixTimeEndMs != cancelTime.UnixMilli() {
		t.Fatalf("CancelOp UnixTimeEndMs = %d, want %d", stored2.UnixTimeEndMs, cancelTime.UnixMilli())
	}
	if stored2.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("CancelOp status = %v, want STATUS_SYSTEM_CANCELLED", stored2.Status)
	}
	if !strings.Contains(stored2.DisplayMessage, "plan deleted") {
		t.Fatalf("CancelOp DisplayMessage = %q, want 'plan deleted'", stored2.DisplayMessage)
	}

	// Verify nil opLog and nil logStore do not panic.
	nilExec := newTaskExecutor(nil, nil, nil, func(task tasks.Task, op *v1.Operation) tasks.TaskRunner {
		return newTaskRunnerImpl(&Orchestrator{}, task, op)
	}, nil)
	if err := nilExec.Run(context.Background(), tasks.ScheduledTask{
		Task: &tasks.GenericOneoffTask{
			BaseTask: tasks.BaseTask{TaskType: "noop", TaskName: "noop"},
			Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
		},
		RunAt: time.Now(),
		Op:    &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
	}); err != nil {
		t.Fatalf("nil-backed Run error = %v", err)
	}
}
