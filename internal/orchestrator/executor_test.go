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
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"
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
			RunAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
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

	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name           string
		cancelStatus   v1.OperationStatus
		wantStatus     v1.OperationStatus
		wantNoteSubstr string
	}{
		{
			name:           "CancelOperation records user cancellation",
			cancelStatus:   v1.OperationStatus_STATUS_USER_CANCELLED,
			wantStatus:     v1.OperationStatus_STATUS_USER_CANCELLED,
			wantNoteSubstr: "note: task was cancelled by user request",
		},
		{
			name:           "CancelOperation records system cancellation",
			cancelStatus:   v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
			wantStatus:     v1.OperationStatus_STATUS_SYSTEM_CANCELLED,
			wantNoteSubstr: "note: task was cancelled by system",
		},
		{
			name:           "parentCtx cancellation records error and shutdown note",
			cancelStatus:   v1.OperationStatus_STATUS_UNKNOWN,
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
				RunAt:   fixedNow,
				ProtoOp: &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
				Do: func(ctx context.Context, _ tasks.ScheduledTask, _ tasks.TaskRunner) error {
					close(started)
					<-ctx.Done()
					return ctx.Err()
				},
			}

			st, err := orch.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, fixedNow)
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

			if tc.cancelStatus != v1.OperationStatus_STATUS_UNKNOWN {
				if err := orch.CancelOperation(st.Op.Id, tc.cancelStatus); err != nil {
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

	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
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
		RunAt:   fixedNow,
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

	st, err := orch.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, fixedNow)
	if err != nil {
		t.Fatalf("CreateUnscheduledTask: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- orch.RunTask(context.Background(), st)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task to start")
	}

	if err := orch.CancelOperation(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunTask to finish")
	}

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

func TestExecutorCurTimeAndNilGuards(t *testing.T) {
	t.Parallel()

	t.Run("RunTask stamps start and end with injected curTime", func(t *testing.T) {
		t.Parallel()
		var clockMu sync.Mutex
		startTime := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)
		endTime := startTime.Add(45 * time.Second)
		cur := startTime

		repo1 := makeTestRepo(t, "repo1")
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "test-instance",
			Repos:    []*v1.Repo{repo1},
		})
		orch.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return cur
		}

		task := &tasks.GenericOneoffTask{
			BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "timed task", TaskRepo: repo1, TaskPlanID: "plan1"},
			RunAt:    startTime,
			ProtoOp:  &v1.Operation{Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
			Do: func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
				clockMu.Lock()
				cur = endTime
				clockMu.Unlock()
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
		if stored.UnixTimeStartMs != startTime.UnixMilli() || stored.UnixTimeEndMs != endTime.UnixMilli() {
			t.Fatalf("timestamps = (%d, %d), want (%d, %d)",
				stored.UnixTimeStartMs, stored.UnixTimeEndMs, startTime.UnixMilli(), endTime.UnixMilli())
		}
	})

	t.Run("cancelOp uses injected curTime and prepends reason to DisplayMessage", func(t *testing.T) {
		t.Parallel()
		startTime := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)
		cancelTime := startTime.Add(2 * time.Minute)
		repo1 := makeTestRepo(t, "repo1")
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "test-instance",
			Repos:    []*v1.Repo{repo1},
		})
		orch.now = func() time.Time { return cancelTime }

		cases := []struct {
			name        string
			initialMsg  string
			wantMessage string
		}{
			{"empty initial message", "", "plan deleted"},
			{"non-empty initial message prepends", "previous details", "plan deleted\n\nprevious details"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				op := &v1.Operation{
					InstanceId:      "test-instance",
					RepoId:          repo1.Id,
					RepoGuid:        repo1.Guid,
					PlanId:          "plan1",
					Status:          v1.OperationStatus_STATUS_PENDING,
					UnixTimeStartMs: startTime.UnixMilli(),
					DisplayMessage:  tc.initialMsg,
					Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
				}
				if err := opLog.Add(op); err != nil {
					t.Fatalf("opLog.Add: %v", err)
				}
				if err := orch.cancelOp(op, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, errors.New("plan deleted")); err != nil {
					t.Fatalf("cancelOp: %v", err)
				}
				stored, err := opLog.Get(op.Id)
				if err != nil {
					t.Fatalf("opLog.Get: %v", err)
				}
				if stored.UnixTimeEndMs != cancelTime.UnixMilli() {
					t.Fatalf("UnixTimeEndMs = %d, want %d", stored.UnixTimeEndMs, cancelTime.UnixMilli())
				}
				if stored.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
					t.Fatalf("status = %v, want STATUS_SYSTEM_CANCELLED", stored.Status)
				}
				if stored.DisplayMessage != tc.wantMessage {
					t.Fatalf("DisplayMessage = %q, want %q", stored.DisplayMessage, tc.wantMessage)
				}
			})
		}
	})

	t.Run("zero-value Orchestrator handles RunTask without panicking", func(t *testing.T) {
		t.Parallel()
		bare := &Orchestrator{}
		if err := bare.RunTask(context.Background(), tasks.ScheduledTask{
			Task: &tasks.GenericOneoffTask{
				BaseTask: tasks.BaseTask{TaskType: "noop", TaskName: "noop"},
				Do:       func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error { return nil },
			},
			RunAt: time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC),
			Op:    &v1.Operation{Id: 42, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}}},
		}); err != nil {
			t.Fatalf("bare Orchestrator RunTask error = %v", err)
		}
	})
}

func TestPrepareRetryAttempt(t *testing.T) {
	t.Parallel()

	t.Run("deletes previous hook children for matching parent op on retry", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
		})

		parentOp := &v1.Operation{
			InstanceId:      "inst1",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          "plan1",
			FlowId:          100,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: 1000,
			Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}
		if err := opLog.Add(parentOp); err != nil {
			t.Fatal(err)
		}
		matchingHook := &v1.Operation{
			InstanceId:      "inst1",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          "plan1",
			FlowId:          100,
			Status:          v1.OperationStatus_STATUS_ERROR,
			UnixTimeStartMs: 1001,
			Op:              &v1.Operation_OperationRunHook{OperationRunHook: &v1.OperationRunHook{ParentOp: parentOp.Id}},
		}
		otherParentHook := &v1.Operation{
			InstanceId:      "inst1",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          "plan1",
			FlowId:          100,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: 1002,
			Op:              &v1.Operation_OperationRunHook{OperationRunHook: &v1.OperationRunHook{ParentOp: parentOp.Id + 999}},
		}
		if err := opLog.Add(matchingHook, otherParentHook); err != nil {
			t.Fatal(err)
		}

		// retryCount == 0 is a no-op.
		parentOp = orch.prepareOperationForRetry(parentOp, nil, 0)
		if parentOp.DisplayMessage != "" {
			t.Fatalf("expected empty DisplayMessage for retryCount=0, got %q", parentOp.DisplayMessage)
		}
		if _, err := opLog.Get(matchingHook.Id); err != nil {
			t.Fatalf("expected hook op to stay for retryCount=0: %v", err)
		}

		// retryCount == 2 sets message and deletes only matching parent's hook op.
		parentOp = orch.prepareOperationForRetry(parentOp, nil, 2)
		if parentOp.DisplayMessage != "running after 2 retries" {
			t.Fatalf("DisplayMessage = %q, want %q", parentOp.DisplayMessage, "running after 2 retries")
		}
		if _, err := opLog.Get(matchingHook.Id); !errors.Is(err, oplog.ErrNotExist) {
			t.Fatalf("expected matching hook op deleted, got err=%v", err)
		}
		if _, err := opLog.Get(otherParentHook.Id); err != nil {
			t.Fatalf("expected unrelated hook op preserved, got err=%v", err)
		}
	})

	t.Run("nil OpLog updates message without panicking", func(t *testing.T) {
		t.Parallel()
		bare := &Orchestrator{}
		op := &v1.Operation{Id: 1}
		op = bare.prepareOperationForRetry(op, nil, 1)
		if op.DisplayMessage != "running after 1 retries" {
			t.Fatalf("DisplayMessage = %q, want %q", op.DisplayMessage, "running after 1 retries")
		}
	})

	t.Run("cancelled in dequeue-to-run window skips prepareOperationForRetry and preserves prior hooks and logs", func(t *testing.T) {
		t.Parallel()
		repo1 := makeTestRepo(t, "repo1")
		orch, _, opLog := newTestOrchestratorWithOpLog(t, &v1.Config{
			Instance: "inst1",
			Repos:    []*v1.Repo{repo1},
		})
		ls, err := logstore.NewLogStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewLogStore: %v", err)
		}
		t.Cleanup(func() { _ = ls.Close() })
		orch.logStore = ls

		originalOp := &v1.Operation{
			InstanceId:      "inst1",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          "plan1",
			FlowId:          200,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: 1000,
			Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}
		parentOp := proto.Clone(originalOp).(*v1.Operation)
		parentOp.DisplayMessage = "waiting for retry"
		parentOp.Logref = "t-prior-attempt"
		if err := opLog.Add(parentOp); err != nil {
			t.Fatal(err)
		}
		w, err := ls.Create("t-prior-attempt", parentOp.Id, 0)
		if err != nil {
			t.Fatalf("ls.Create: %v", err)
		}
		_, _ = w.Write([]byte("attempt 1 log"))
		_ = w.Close()

		priorHook := &v1.Operation{
			InstanceId:      "inst1",
			RepoId:          repo1.Id,
			RepoGuid:        repo1.Guid,
			PlanId:          "plan1",
			FlowId:          200,
			Status:          v1.OperationStatus_STATUS_ERROR,
			UnixTimeStartMs: 1001,
			Op:              &v1.Operation_OperationRunHook{OperationRunHook: &v1.OperationRunHook{ParentOp: parentOp.Id}},
		}
		if err := opLog.Add(priorHook); err != nil {
			t.Fatal(err)
		}

		// Simulate user cancel arriving in the dequeue-to-run window.
		orch.schedMu.Lock()
		orch.activeOps[parentOp.Id] = &activeOp{fromQueue: true, cancelStatus: v1.OperationStatus_STATUS_USER_CANCELLED}
		orch.schedMu.Unlock()

		var ran bool
		st := tasks.ScheduledTask{
			Task: &tasks.GenericOneoffTask{
				BaseTask: tasks.BaseTask{TaskType: tasks.TaskTypeBackup, TaskName: "retry task", TaskRepo: repo1, TaskPlanID: "plan1"},
				Do: func(context.Context, tasks.ScheduledTask, tasks.TaskRunner) error {
					ran = true
					return nil
				},
			},
			RunAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
			Op:    parentOp,
		}
		err = orch.runTask(context.Background(), &st, 1, originalOp)
		if !errors.Is(err, tasks.TaskCancelledError{}) {
			t.Fatalf("runTask error = %v, want TaskCancelledError", err)
		}
		if ran {
			t.Fatal("cancelled retry task body must not execute")
		}
		if _, err := opLog.Get(priorHook.Id); err != nil {
			t.Fatalf("prior attempt hook op must be preserved when retry is cancelled before running: %v", err)
		}
		if logs, err := ls.FindLogsWithParent(parentOp.Id); err != nil || len(logs) != 1 || logs[0] != "t-prior-attempt" {
			t.Fatalf("prior attempt log must be preserved when retry is cancelled before running: logs=%v err=%v", logs, err)
		}
		stored, err := opLog.Get(parentOp.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if stored.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
			t.Fatalf("status = %v, want STATUS_USER_CANCELLED", stored.Status)
		}
		if stored.Logref != "t-prior-attempt" {
			t.Fatalf("Logref = %q, want %q preserved", stored.Logref, "t-prior-attempt")
		}
		if strings.Contains(stored.DisplayMessage, "running after 1 retries") {
			t.Fatalf("DisplayMessage must not claim retry ran, got %q", stored.DisplayMessage)
		}
	})
}

// TestFinalizeOpSkipsUpdateWhenOpIDZero runs non-parallel because it swaps the global zap logger.
func TestFinalizeOpSkipsUpdateWhenOpIDZero(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	undo := zap.ReplaceGlobals(zap.New(core))
	defer undo()

	repo1 := makeTestRepo(t, "repo1")
	orch, _, _ := newTestOrchestratorWithOpLog(t, &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	})

	cases := []struct {
		name       string
		err        error
		wantStatus v1.OperationStatus
	}{
		{"success op with zero ID", nil, v1.OperationStatus_STATUS_SUCCESS},
		{"failed op with zero ID", errors.New("boom"), v1.OperationStatus_STATUS_ERROR},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := &v1.Operation{
				Status: v1.OperationStatus_STATUS_INPROGRESS,
				Op:     &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
			}
			orch.finalizeOp(context.Background(), op, tc.err, v1.OperationStatus_STATUS_UNKNOWN)
			if op.Status != tc.wantStatus {
				t.Fatalf("op.Status = %v, want %v", op.Status, tc.wantStatus)
			}
			if op.UnixTimeEndMs == 0 {
				t.Fatal("expected UnixTimeEndMs to be stamped")
			}
		})
	}

	if logs.Len() != 0 {
		t.Fatalf("expected 0 error logs for op.Id == 0, got %d: %+v", logs.Len(), logs.All())
	}
}
