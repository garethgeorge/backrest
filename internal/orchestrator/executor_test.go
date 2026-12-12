package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

func newTestExecutor(t *testing.T) (*taskExecutor, *oplog.OpLog) {
	t.Helper()
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{{Id: "repo1", Guid: "guid-1"}},
	}
	state := newConfigState(nil)
	if _, _, _, err := state.Apply(cfg, time.Now()); err != nil {
		t.Fatalf("state.Apply: %v", err)
	}
	orch := &Orchestrator{OpLog: opLog, logStore: ls, state: state}
	exec := newTaskExecutor(opLog, ls, state.InstanceID, func(tk tasks.Task, op *v1.Operation) tasks.TaskRunner {
		return newTaskRunnerImpl(orch, tk, op)
	})
	return exec, opLog
}

func makeOpOneoffTask(name string, withOp bool, do func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error) tasks.Task {
	var protoOp *v1.Operation
	if withOp {
		protoOp = &v1.Operation{
			Op: &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
		}
	}
	return &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeCheck,
			TaskName:   name,
			TaskRepo:   &v1.Repo{Id: "repo1", Guid: "guid-1"},
			TaskPlanID: tasks.PlanForSystemTasks,
		},
		RunAt:   time.Now(),
		ProtoOp: protoOp,
		Do:      do,
	}
}

func TestTaskExecutorRunOutcomes(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		st, err := exec.CreateScheduledTask(makeOpOneoffTask("ok", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			return nil
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask: %v", err)
		}
		if err := exec.Run(context.Background(), st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		got, err := opLog.Get(st.Op.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if got.Status != v1.OperationStatus_STATUS_SUCCESS || got.UnixTimeEndMs == 0 || got.Logref == "" {
			t.Fatalf("unexpected success op: %+v", got)
		}
	})

	t.Run("warning status preserved on nil error", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		st, err := exec.CreateScheduledTask(makeOpOneoffTask("warn", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			st.Op.Status = v1.OperationStatus_STATUS_WARNING
			st.Op.DisplayMessage = "partial warning"
			return nil
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask: %v", err)
		}
		if err := exec.Run(context.Background(), st); err != nil {
			t.Fatalf("Run: %v", err)
		}
		got, err := opLog.Get(st.Op.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if got.Status != v1.OperationStatus_STATUS_WARNING {
			t.Fatalf("expected STATUS_WARNING, got %v", got.Status)
		}
	})

	t.Run("normal error marks STATUS_ERROR", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		st, err := exec.CreateScheduledTask(makeOpOneoffTask("err", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			return errors.New("boom")
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask: %v", err)
		}
		if err := exec.Run(context.Background(), st); err == nil {
			t.Fatal("expected error")
		}
		got, err := opLog.Get(st.Op.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if got.Status != v1.OperationStatus_STATUS_ERROR || !strings.Contains(got.DisplayMessage, "boom") {
			t.Fatalf("unexpected error op: %+v", got)
		}
	})

	t.Run("TaskCancelledError marks STATUS_USER_CANCELLED", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		st, err := exec.CreateScheduledTask(makeOpOneoffTask("cancelled", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			return tasks.TaskCancelledError{}
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask: %v", err)
		}
		if err := exec.Run(context.Background(), st); !errors.Is(err, tasks.TaskCancelledError{}) {
			t.Fatalf("expected TaskCancelledError, got %v", err)
		}
		got, err := opLog.Get(st.Op.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if got.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
			t.Fatalf("expected STATUS_USER_CANCELLED, got %v", got.Status)
		}
	})

	t.Run("CancelRunning records requested status and note", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		started := make(chan struct{})
		st, err := exec.CreateScheduledTask(makeOpOneoffTask("user-cancel", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask: %v", err)
		}

		done := make(chan error, 1)
		go func() { done <- exec.Run(context.Background(), st) }()

		<-started
		if !exec.CancelRunning(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED) {
			t.Fatal("expected CancelRunning to find running task")
		}
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		got, err := opLog.Get(st.Op.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if got.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
			t.Fatalf("expected STATUS_USER_CANCELLED, got %v", got.Status)
		}
		if !strings.Contains(got.DisplayMessage, "cancelled by user request") {
			t.Fatalf("expected user-cancel note in DisplayMessage, got %q", got.DisplayMessage)
		}
	})

	t.Run("parent context cancel marks shutdown note", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		st, err := exec.CreateScheduledTask(makeOpOneoffTask("shutdown-cancel", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask: %v", err)
		}

		done := make(chan error, 1)
		go func() { done <- exec.Run(ctx, st) }()
		<-started
		cancel()
		<-done

		got, err := opLog.Get(st.Op.Id)
		if err != nil {
			t.Fatalf("opLog.Get: %v", err)
		}
		if got.Status != v1.OperationStatus_STATUS_ERROR {
			t.Fatalf("expected STATUS_ERROR, got %v", got.Status)
		}
		if !strings.Contains(got.DisplayMessage, "instance shutdown") {
			t.Fatalf("expected shutdown note in DisplayMessage, got %q", got.DisplayMessage)
		}
	})

	t.Run("nil op and self-deleted op succeed cleanly", func(t *testing.T) {
		exec, opLog := newTestExecutor(t)
		stNil, err := exec.CreateScheduledTask(makeOpOneoffTask("nil-op", false, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			return nil
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask(nil-op): %v", err)
		}
		if err := exec.Run(context.Background(), stNil); err != nil {
			t.Fatalf("Run(nil-op): %v", err)
		}

		stDel, err := exec.CreateScheduledTask(makeOpOneoffTask("self-delete", true, func(ctx context.Context, st tasks.ScheduledTask, r tasks.TaskRunner) error {
			return r.DeleteOperation(st.Op.Id)
		}), time.Now())
		if err != nil {
			t.Fatalf("CreateScheduledTask(self-delete): %v", err)
		}
		if err := exec.Run(context.Background(), stDel); err != nil {
			t.Fatalf("Run(self-delete): %v", err)
		}
		if _, err := opLog.Get(stDel.Op.Id); !errors.Is(err, oplog.ErrNotExist) {
			t.Fatalf("expected ErrNotExist for self-deleted op, got %v", err)
		}
	})
}

func TestTaskExecutorRetryHelpers(t *testing.T) {
	t.Parallel()

	exec, opLog := newTestExecutor(t)
	parent := &v1.Operation{
		InstanceId:      "inst1",
		RepoId:          "repo1",
		RepoGuid:        "guid-1",
		PlanId:          "plan1",
		Status:          v1.OperationStatus_STATUS_PENDING,
		UnixTimeStartMs: 1000,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if err := opLog.Add(parent); err != nil {
		t.Fatalf("opLog.Add(parent): %v", err)
	}
	originalOp := proto.Clone(parent).(*v1.Operation)

	childHook := &v1.Operation{
		InstanceId:      "inst1",
		RepoId:          "repo1",
		RepoGuid:        "guid-1",
		PlanId:          "plan1",
		FlowId:          parent.FlowId,
		Status:          v1.OperationStatus_STATUS_ERROR,
		UnixTimeStartMs: 1000,
		Op: &v1.Operation_OperationRunHook{
			OperationRunHook: &v1.OperationRunHook{ParentOp: parent.Id, Name: "hook1"},
		},
	}
	if err := opLog.Add(childHook); err != nil {
		t.Fatalf("opLog.Add(childHook): %v", err)
	}

	// Mutate parent as if attempt 1 ran and failed.
	parent.Status = v1.OperationStatus_STATUS_INPROGRESS
	parent.Logref = "t-attempt-1"
	parent.DisplayMessage = "transient failure"

	nextRun := time.Unix(2000, 0)
	resetOp := exec.ResetOpForRetry(originalOp, nextRun, 30*time.Second)
	if resetOp.Status != v1.OperationStatus_STATUS_PENDING || resetOp.UnixTimeStartMs != nextRun.UnixMilli() || resetOp.UnixTimeEndMs != 0 || resetOp.Logref != "" {
		t.Fatalf("unexpected reset op: %+v", resetOp)
	}
	stored, err := opLog.Get(parent.Id)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if stored.Status != v1.OperationStatus_STATUS_PENDING || stored.UnixTimeStartMs != nextRun.UnixMilli() {
		t.Fatalf("unexpected stored reset op: %+v", stored)
	}

	exec.PrepareRetryAttempt(resetOp, 1)
	if resetOp.DisplayMessage != "running after 1 retries" {
		t.Fatalf("unexpected retry display message: %q", resetOp.DisplayMessage)
	}
	if _, err := opLog.Get(childHook.Id); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("expected child hook op %d to be deleted, got err=%v", childHook.Id, err)
	}
}
