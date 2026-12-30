//go:build tray

package main

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
)

func newTestOpLog(t *testing.T) *oplog.OpLog {
	t.Helper()
	log, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	return log
}

var opStartTime int64 = 1_000

func backupOp(status v1.OperationStatus) *v1.Operation {
	opStartTime += 1_000
	return &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          "test-repo",
		RepoGuid:        "test-repo",
		PlanId:          "test-plan",
		UnixTimeStartMs: opStartTime,
		UnixTimeEndMs:   opStartTime + 500,
		Status:          status,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
}

func nonBackupOp(status v1.OperationStatus) *v1.Operation {
	opStartTime += 1_000
	return &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          "test-repo",
		RepoGuid:        "test-repo",
		PlanId:          "test-plan",
		UnixTimeStartMs: opStartTime,
		UnixTimeEndMs:   opStartTime + 500,
		Status:          status,
		Op:              &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}},
	}
}

func TestComputeStatus(t *testing.T) {
	log := newTestOpLog(t)

	// No operations yet.
	if state, _ := computeStatus(log); state != stateIdle {
		t.Fatalf("empty oplog: got %v, want stateIdle", state)
	}

	steps := []struct {
		name string
		op   *v1.Operation
		want trayState
	}{
		{"successful backup", backupOp(v1.OperationStatus_STATUS_SUCCESS), stateOK},
		{"failed backup is newest", backupOp(v1.OperationStatus_STATUS_ERROR), stateError},
		{"non-backup success is ignored", nonBackupOp(v1.OperationStatus_STATUS_SUCCESS), stateError},
		{"warning backup is newest", backupOp(v1.OperationStatus_STATUS_WARNING), stateWarning},
		{"in-progress backup shows running", backupOp(v1.OperationStatus_STATUS_INPROGRESS), stateRunning},
		{"completed success after run", backupOp(v1.OperationStatus_STATUS_SUCCESS), stateOK},
		// The orchestrator pre-creates a PENDING op for the next scheduled run; it
		// must be skipped so the icon reflects the last real backup, not "running".
		{"pending scheduled backup is ignored", backupOp(v1.OperationStatus_STATUS_PENDING), stateOK},
	}

	for _, s := range steps {
		if err := log.Add(s.op); err != nil {
			t.Fatalf("%s: Add: %v", s.name, err)
		}
		if state, _ := computeStatus(log); state != s.want {
			t.Errorf("%s: got state %v, want %v", s.name, state, s.want)
		}
	}
}

func TestComputeStatusInProgressOverridesOlderResult(t *testing.T) {
	log := newTestOpLog(t)

	if err := log.Add(backupOp(v1.OperationStatus_STATUS_ERROR)); err != nil {
		t.Fatal(err)
	}
	if err := log.Add(backupOp(v1.OperationStatus_STATUS_INPROGRESS)); err != nil {
		t.Fatal(err)
	}
	if state, _ := computeStatus(log); state != stateRunning {
		t.Errorf("in-progress over older error: got %v, want stateRunning", state)
	}
}

func TestWebUIURL(t *testing.T) {
	tests := []struct {
		bind string
		want string
	}{
		{"", "http://localhost:9898"},
		{":9898", "http://localhost:9898"},
		{"0.0.0.0:9898", "http://localhost:9898"},
		{"[::]:9898", "http://localhost:9898"},
		{"127.0.0.1:9898", "http://127.0.0.1:9898"},
		{"127.0.0.2:8080", "http://127.0.0.2:8080"},
		{"192.168.1.50:9898", "http://192.168.1.50:9898"},
		{"[::1]:9898", "http://[::1]:9898"},
		{"localhost:9898", "http://localhost:9898"},
	}
	for _, tt := range tests {
		if got := webUIURL(tt.bind); got != tt.want {
			t.Errorf("webUIURL(%q) = %q, want %q", tt.bind, got, tt.want)
		}
	}
}
