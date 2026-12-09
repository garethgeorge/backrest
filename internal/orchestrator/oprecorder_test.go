package orchestrator

import (
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func newRecordedRun(t *testing.T, log *oplog.OpLog, j *job, retryCount int) run {
	t.Helper()
	op := &v1.Operation{
		InstanceId: "instance1", RepoId: "repo1", RepoGuid: "guid1", PlanId: "plan1",
		Status: v1.OperationStatus_STATUS_PENDING, DisplayMessage: "earlier", UnixTimeStartMs: 1,
		Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if err := log.Add(op); err != nil {
		t.Fatal(err)
	}
	return run{job: j, retryCount: retryCount, ScheduledTask: tasks.ScheduledTask{Op: op}}
}

func TestOplogRecorderDiscarded(t *testing.T) {
	log := newTestOpLog(t)
	rec := oplogRecorder{log: log, now: func() time.Time { return time.Unix(1_000_000, 0) }}
	j := &job{}
	placeholder := newRecordedRun(t, log, j, 0)
	attempted := newRecordedRun(t, log, j, 1)
	oneoff := newRecordedRun(t, log, nil, 0)
	reason := errors.New("schedule reset")

	rec.discarded([]discardedRun{{placeholder, reason}, {attempted, reason}, {oneoff, reason}})

	if _, err := log.Get(placeholder.Op.Id); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("placeholder op: want deleted, got %v", err)
	}
	for name, r := range map[string]run{"attempted job run": attempted, "one-off": oneoff} {
		op, err := log.Get(r.Op.Id)
		if err != nil {
			t.Fatalf("%s op deleted: %v", name, err)
		}
		if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED || op.UnixTimeEndMs != 1_000_000_000 || op.DisplayMessage != "schedule reset\n\nearlier" {
			t.Fatalf("%s op = status %v, end %d, message %q", name, op.Status, op.UnixTimeEndMs, op.DisplayMessage)
		}
	}
}

func TestOplogRecorderRetries(t *testing.T) {
	log := newTestOpLog(t)
	rec := oplogRecorder{log: log, now: func() time.Time { return time.Unix(1_000_000, 0) }}

	r := newRecordedRun(t, log, nil, 1)
	r.RunAt = time.Unix(2_000_000, 0)
	rec.retrying(&r, time.Minute)
	op, _ := log.Get(r.Op.Id)
	if op.UnixTimeStartMs != r.RunAt.UnixMilli() || !strings.Contains(op.DisplayMessage, "waiting for retry") {
		t.Fatalf("retrying: start %d, message %q", op.UnixTimeStartMs, op.DisplayMessage)
	}

	r = newRecordedRun(t, log, nil, 1)
	rec.retryAbandoned(&r, "plan removed")
	op, _ = log.Get(r.Op.Id)
	if op.Status != v1.OperationStatus_STATUS_ERROR || op.UnixTimeEndMs == 0 || op.DisplayMessage != "retry abandoned: plan removed\n\nearlier" {
		t.Fatalf("retryAbandoned: status %v, end %d, message %q", op.Status, op.UnixTimeEndMs, op.DisplayMessage)
	}

	r = newRecordedRun(t, log, nil, 0)
	if err := rec.cancelled(&r, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatal(err)
	}
	op, _ = log.Get(r.Op.Id)
	if op.Status != v1.OperationStatus_STATUS_USER_CANCELLED || op.UnixTimeEndMs == 0 {
		t.Fatalf("cancelled: status %v, end %d", op.Status, op.UnixTimeEndMs)
	}
}
