package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

type clockJumpBackupFixture struct {
	orch    *Orchestrator
	cfg     *v1.Config
	log     *oplog.OpLog
	running scheduledEntry
	now     time.Time
}

func newClockJumpBackupFixture(t *testing.T) clockJumpBackupFixture {
	t.Helper()
	now := time.Now().Truncate(time.Millisecond)
	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64), Uri: "/tmp/repo"}
	plan := &v1.Plan{
		Id:    "plan1",
		Repo:  repo.Id,
		Paths: []string{"/tmp/backup"},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 12},
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
		},
	}
	cfg := config.NewDefaultConfig()
	cfg.Instance = "instance1"
	cfg.Repos = []*v1.Repo{repo}
	cfg.Plans = []*v1.Plan{plan}

	log, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	previousEnd := now.Add(-13 * time.Hour)
	if err := log.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: previousEnd.Add(-time.Minute).UnixMilli(),
		UnixTimeEndMs:   previousEnd.UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	mgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator("", mgr, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	var running scheduledEntry
	for _, queued := range queuedBackups(orch, plan.Id) {
		running = queued
		break
	}
	if running.Task == nil {
		t.Fatal("overdue backup was not scheduled")
	}
	if !running.RunAt.Before(now) {
		t.Fatalf("backup was not overdue: %v >= %v", running.RunAt, now)
	}
	orch.scheduler.queue.Remove(running) // The task has left the queue and is running.
	return clockJumpBackupFixture{orch: orch, cfg: cfg, log: log, running: running, now: now}
}

func TestClockJumpDoesNotDuplicateRunningBackup(t *testing.T) {
	t.Parallel()
	for _, status := range []v1.OperationStatus{
		v1.OperationStatus_STATUS_PENDING,    // Dequeued, before RunTask marks it in progress.
		v1.OperationStatus_STATUS_INPROGRESS, // Backup already running.
	} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			f := newClockJumpBackupFixture(t)
			f.running.Op.Status = status
			f.running.Op.UnixTimeStartMs = f.now.UnixMilli()
			if err := f.log.Update(f.running.Op); err != nil {
				t.Fatal(err)
			}
			if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
				t.Fatal(err)
			}
			if backups := queuedBackups(f.orch, "plan1"); len(backups) != 0 {
				t.Fatalf("queue reset duplicated an active backup: %d queued", len(backups))
			}

			finished := f.now.Add(5 * time.Minute)
			f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
			f.running.Op.UnixTimeEndMs = finished.UnixMilli()
			if err := f.log.Update(f.running.Op); err != nil {
				t.Fatal(err)
			}
			f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil)
			backups := queuedBackups(f.orch, "plan1")
			if len(backups) != 1 {
				t.Fatalf("expected one next backup after completion, got %d", len(backups))
			}
			want := finished.Add(12 * time.Hour)
			if !backups[0].RunAt.Equal(want) {
				t.Fatalf("next run = %v, want %v", backups[0].RunAt, want)
			}
		})
	}
}

func TestQueueResetAfterBackupFinishesDoesNotDuplicateNextRun(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	finished := f.now.Add(5 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil)
	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 {
		t.Fatalf("expected one next backup, got %d", len(backups))
	}
	if want := finished.Add(12 * time.Hour); !backups[0].RunAt.Equal(want) {
		t.Fatalf("next run = %v, want %v", backups[0].RunAt, want)
	}
}

func TestQueueResetDoesNotRestoreRemovedBackupPlan(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	updated := proto.Clone(f.cfg).(*v1.Config)
	updated.Plans = nil
	if err := f.orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = f.now.Add(5 * time.Minute).UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil)
	if backups := queuedBackups(f.orch, "plan1"); len(backups) != 0 {
		t.Fatalf("removed plan was rescheduled: %d backups", len(backups))
	}
}

func TestQueueResetPreservesBackupRetry(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	original := proto.Clone(f.running.Op).(*v1.Operation)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
		t.Fatal(err)
	}
	retryErr := &tasks.TaskRetryError{
		Err:     errors.New("temporary backup failure"),
		Backoff: func(int) time.Duration { return time.Hour },
	}
	if !f.orch.scheduler.handleCompletion(context.Background(), &f.running, retryErr, original) {
		t.Fatal("expected the active backup to be retried")
	}
	retries := queuedBackups(f.orch, "plan1")
	if len(retries) != 1 || retries[0].Op.GetId() != f.running.Op.GetId() {
		t.Fatalf("expected one retry of the same operation, got %d", len(retries))
	}
	if delay := retries[0].RunAt.Sub(f.now); delay < 59*time.Minute || delay > 61*time.Minute {
		t.Fatalf("retry backoff = %v, want about one hour", delay)
	}
	f.orch.scheduler.queue.Remove(retries[0])
	retry := retries[0]
	finished := retry.RunAt.Add(5 * time.Minute)
	retry.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	retry.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(retry.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &retry, nil, nil)
	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || !backups[0].RunAt.Equal(time.UnixMilli(finished.UnixMilli()).Add(12*time.Hour)) {
		t.Fatalf("expected one next backup after retry, got %v", backups)
	}
}

func TestQueueResetAfterBackupRetryQueuedPreservesUnchangedPlan(t *testing.T) {
	t.Parallel()

	t.Run("unchanged plan preserves retry across reset and unrelated config saves", func(t *testing.T) {
		t.Parallel()
		f := newClockJumpBackupFixture(t)
		original := proto.Clone(f.running.Op).(*v1.Operation)
		f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
		if err := f.log.Update(f.running.Op); err != nil {
			t.Fatal(err)
		}

		// Queue the retry BEFORE any reset runs.
		retryErr := &tasks.TaskRetryError{
			Err:     errors.New("temporary backup failure"),
			Backoff: func(int) time.Duration { return time.Hour },
		}
		if !f.orch.scheduler.handleCompletion(context.Background(), &f.running, retryErr, original) {
			t.Fatal("expected the active backup to be retried")
		}
		initialRetries := queuedBackups(f.orch, "plan1")
		if len(initialRetries) != 1 {
			t.Fatalf("expected 1 queued retry, got %d", len(initialRetries))
		}
		wantOpID := initialRetries[0].Op.GetId()
		wantRunAt := initialRetries[0].RunAt

		// Reset 1: ScheduleDefaultTasks with the unchanged config (e.g. clock jump).
		if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
			t.Fatalf("ScheduleDefaultTasks: %v", err)
		}
		retries := queuedBackups(f.orch, "plan1")
		if len(retries) != 1 {
			t.Fatalf("after ScheduleDefaultTasks: expected 1 queued retry, got %d", len(retries))
		}
		if retries[0].Op.GetId() != wantOpID || !retries[0].RunAt.Equal(wantRunAt) || retries[0].retryCount != 1 {
			t.Fatalf("after ScheduleDefaultTasks: got (opID=%d, runAt=%v, retryCount=%d), want (opID=%d, runAt=%v, retryCount=1)",
				retries[0].Op.GetId(), retries[0].RunAt, retries[0].retryCount, wantOpID, wantRunAt)
		}

		// Reset 2: applyConfig with bumped Modno and an unrelated plan added (SetConfig path).
		updated := proto.Clone(f.cfg).(*v1.Config)
		updated.Modno++
		plan2 := proto.Clone(updated.Plans[0]).(*v1.Plan)
		plan2.Id = "plan2"
		updated.Plans = append(updated.Plans, plan2)
		if err := f.orch.applyConfig(updated); err != nil {
			t.Fatalf("applyConfig(unrelated change): %v", err)
		}
		retries = queuedBackups(f.orch, "plan1")
		if len(retries) != 1 {
			t.Fatalf("after applyConfig: expected 1 queued retry, got %d", len(retries))
		}
		if retries[0].Op.GetId() != wantOpID || !retries[0].RunAt.Equal(wantRunAt) || retries[0].retryCount != 1 {
			t.Fatalf("after applyConfig: got (opID=%d, runAt=%v, retryCount=%d), want (opID=%d, runAt=%v, retryCount=1)",
				retries[0].Op.GetId(), retries[0].RunAt, retries[0].retryCount, wantOpID, wantRunAt)
		}
		if _, err := f.log.Get(wantOpID); err != nil {
			t.Fatalf("expected preserved retry op %d to remain in oplog: %v", wantOpID, err)
		}
		if len(queuedBackups(f.orch, "plan2")) != 1 {
			t.Fatalf("expected unrelated plan2 to be scheduled")
		}

		// Completing the preserved retry schedules the next regular backup.
		retry := retries[0]
		f.orch.scheduler.queue.Remove(retry)
		finished := retry.RunAt.Add(5 * time.Minute)
		retry.Op.Status = v1.OperationStatus_STATUS_SUCCESS
		retry.Op.UnixTimeEndMs = finished.UnixMilli()
		if err := f.log.Update(retry.Op); err != nil {
			t.Fatal(err)
		}
		f.orch.scheduler.handleCompletion(context.Background(), &retry, nil, nil)
		backups := queuedBackups(f.orch, "plan1")
		if len(backups) != 1 || !backups[0].RunAt.Equal(time.UnixMilli(finished.UnixMilli()).Add(12*time.Hour)) {
			t.Fatalf("expected one next backup after preserved retry completed, got %v", backups)
		}
	})

	t.Run("modified or disabled plan drops queued retry", func(t *testing.T) {
		t.Parallel()
		f := newClockJumpBackupFixture(t)
		original := proto.Clone(f.running.Op).(*v1.Operation)
		f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
		if err := f.log.Update(f.running.Op); err != nil {
			t.Fatal(err)
		}

		retryErr := &tasks.TaskRetryError{
			Err:     errors.New("temporary backup failure"),
			Backoff: func(int) time.Duration { return time.Hour },
		}
		if !f.orch.scheduler.handleCompletion(context.Background(), &f.running, retryErr, original) {
			t.Fatal("expected the active backup to be retried")
		}
		oldOpID := f.running.Op.GetId()

		// Disabling the plan's schedule must drop the queued retry.
		disabled := proto.Clone(f.cfg).(*v1.Config)
		disabled.Plans[0].Schedule = &v1.Schedule{
			Schedule: &v1.Schedule_Disabled{Disabled: true},
		}
		if err := f.orch.applyConfig(disabled); err != nil {
			t.Fatalf("applyConfig(disabled): %v", err)
		}
		if backups := queuedBackups(f.orch, "plan1"); len(backups) != 0 {
			t.Fatalf("expected disabled plan to drop queued retry, got %v", backups)
		}
		if _, err := f.log.Get(oldOpID); !errors.Is(err, oplog.ErrNotExist) {
			t.Fatalf("expected dropped retry op %d to be deleted from oplog, got err=%v", oldOpID, err)
		}
	})
}

func queuedBackups(orch *Orchestrator, planID string) []scheduledEntry {
	var backups []scheduledEntry
	for _, queued := range orch.scheduler.queue.GetAll() {
		if queued.Task.Type() == tasks.TaskTypeBackup && queued.Task.PlanID() == planID {
			backups = append(backups, queued)
		}
	}
	return backups
}

func TestClockJumpResetKeepsOtherPlansScheduled(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	updated := proto.Clone(f.cfg).(*v1.Config)
	second := proto.Clone(updated.Plans[0]).(*v1.Plan)
	second.Id = "plan2"
	updated.Plans = append(updated.Plans, second)
	if err := f.orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	if got := len(queuedBackups(f.orch, "plan1")); got != 0 {
		t.Fatalf("active plan was duplicated: %d queued", got)
	}
	if got := len(queuedBackups(f.orch, "plan2")); got != 1 {
		t.Fatalf("other plan was not scheduled once: %d queued", got)
	}
	finished := f.now.Add(5 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil)
	if got := len(queuedBackups(f.orch, "plan1")); got != 1 {
		t.Fatalf("completed plan was not scheduled once: %d queued", got)
	}
	if got := len(queuedBackups(f.orch, "plan2")); got != 1 {
		t.Fatalf("other plan changed after first plan completed: %d queued", got)
	}
	if err := f.orch.ScheduleDefaultTasks(updated); err != nil {
		t.Fatal(err)
	}
	for _, planID := range []string{"plan1", "plan2"} {
		if got := len(queuedBackups(f.orch, planID)); got != 1 {
			t.Fatalf("%s has %d backups after another reset, want one", planID, got)
		}
	}
}

func TestClockJumpUsesCurrentPlanAfterScheduleChange(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	updated := proto.Clone(f.cfg).(*v1.Config)
	updated.Plans[0].Schedule.Schedule = &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}
	if err := f.orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	if got := len(queuedBackups(f.orch, "plan1")); got != 0 {
		t.Fatalf("changed plan scheduled while old backup is active: %d queued", got)
	}
	finished := f.now.Add(5 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil)
	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || !backups[0].RunAt.Equal(finished.Add(24*time.Hour)) {
		t.Fatalf("expected one backup under updated 24h plan, got %v", backups)
	}
}

func TestClockJumpReschedulesAfterFailedBackup(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
			t.Fatal(err)
		}
		if got := len(queuedBackups(f.orch, "plan1")); got != 0 {
			t.Fatalf("reset %d duplicated active backup: %d queued", i, got)
		}
	}
	finished := f.now.Add(5 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_ERROR
	f.running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, errors.New("backup failed"), nil)
	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || !backups[0].RunAt.Equal(finished.Add(12*time.Hour)) {
		t.Fatalf("expected one next backup after failure, got %v", backups)
	}
}

func TestClockJumpConcurrentResetAndCompletion(t *testing.T) {
	t.Parallel()
	for i := 0; i < 25; i++ {
		f := newClockJumpBackupFixture(t)
		finished := f.now.Add(5 * time.Minute)
		f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
		f.running.Op.UnixTimeEndMs = finished.UnixMilli()
		if err := f.log.Update(f.running.Op); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 2)
		go func() { done <- f.orch.ScheduleDefaultTasks(f.cfg) }()
		go func() { f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil); done <- nil }()
		for j := 0; j < 2; j++ {
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("queue reset and completion deadlocked")
			}
		}
		backups := queuedBackups(f.orch, "plan1")
		if len(backups) != 1 || !backups[0].RunAt.Equal(finished.Add(12*time.Hour)) {
			t.Fatalf("iteration %d: expected exactly one next backup, got %v", i, backups)
		}
	}
}

func TestClockJumpTwoActivePlansReset(t *testing.T) {
	t.Parallel()
	f := newClockJumpBackupFixture(t)
	updated := proto.Clone(f.cfg).(*v1.Config)
	second := proto.Clone(updated.Plans[0]).(*v1.Plan)
	second.Id = "plan2"
	updated.Plans = append(updated.Plans, second)
	if err := f.orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	otherBackups := queuedBackups(f.orch, "plan2")
	if len(otherBackups) != 1 {
		t.Fatalf("expected second plan backup, got %d", len(otherBackups))
	}
	other := otherBackups[0]
	f.orch.scheduler.queue.Remove(other)
	for _, active := range []*scheduledEntry{&f.running, &other} {
		active.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
		if err := f.log.Update(active.Op); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.orch.ScheduleDefaultTasks(updated); err != nil {
		t.Fatal(err)
	}
	for _, planID := range []string{"plan1", "plan2"} {
		if got := len(queuedBackups(f.orch, planID)); got != 0 {
			t.Fatalf("active %s was duplicated: %d queued", planID, got)
		}
	}
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = f.now.Add(5 * time.Minute).UnixMilli()
	other.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	other.Op.UnixTimeEndMs = f.now.Add(6 * time.Minute).UnixMilli()
	for _, active := range []*scheduledEntry{&f.running, &other} {
		if err := f.log.Update(active.Op); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan bool, 2)
	go func() { done <- f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil) }()
	go func() { done <- f.orch.scheduler.handleCompletion(context.Background(), &other, nil, nil) }()
	for i := 0; i < 2; i++ {
		select {
		case retried := <-done:
			if retried {
				t.Fatal("successful backup unexpectedly retried")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("parallel plan completions deadlocked")
		}
	}
	for _, planID := range []string{"plan1", "plan2"} {
		if got := len(queuedBackups(f.orch, planID)); got != 1 {
			t.Fatalf("%s has %d next backups, want one", planID, got)
		}
	}
}

func TestClockJumpPreservedOneoffBackupDoesNotSuppressScheduledBackup(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Millisecond)
	repo := &v1.Repo{Id: "repo1", Guid: strings.Repeat("a", 64), Uri: t.TempDir()}
	plan := &v1.Plan{
		Id:    "plan1",
		Repo:  repo.Id,
		Paths: []string{t.TempDir()},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 12},
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
		},
	}
	cfg := config.NewDefaultConfig()
	cfg.Instance = "instance1"
	cfg.Repos = []*v1.Repo{repo}
	cfg.Plans = []*v1.Plan{plan}

	log, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	previousEnd := now.Add(-time.Hour)
	if err := log.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: previousEnd.Add(-time.Minute).UnixMilli(),
		UnixTimeEndMs:   previousEnd.UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	mgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator("", mgr, log, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Queue a manual one-off backup (STATUS_PENDING in OpLog). It must be preserved
	// across queue resets AND must not suppress scheduling the plan's regular backup.
	oneoffOpID, err := orch.ScheduleTask(
		tasks.NewOneoffBackupTask(repo, plan, now.Add(time.Minute), false),
		tasks.TaskPriorityInteractive,
	)
	if err != nil {
		t.Fatalf("ScheduleTask(oneoff backup): %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := orch.rescheduleOnClockJump(); err != nil {
			t.Fatalf("rescheduleOnClockJump %d: %v", i, err)
		}
		backups := queuedBackups(orch, plan.Id)
		var oneoffCount, defaultCount int
		for _, b := range backups {
			if b.isManaged() {
				defaultCount++
			} else if b.Op.GetId() == oneoffOpID {
				oneoffCount++
			}
		}
		if oneoffCount != 1 || defaultCount != 1 {
			t.Fatalf("reset %d: expected 1 preserved oneoff and 1 scheduled backup, got oneoff=%d default=%d (total=%d)",
				i, oneoffCount, defaultCount, len(backups))
		}
	}

	// Verify that when a scheduled backup IS actively running while a one-off
	// backup is also queued, reset preserves the one-off without duplicating the
	// running scheduled backup, and completion reschedules the next regular backup.
	var scheduled scheduledEntry
	for _, b := range queuedBackups(orch, plan.Id) {
		if b.isManaged() {
			scheduled = b
			break
		}
	}
	orch.scheduler.queue.Remove(scheduled)

	scheduled.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := log.Update(scheduled.Op); err != nil {
		t.Fatal(err)
	}
	if err := orch.ScheduleDefaultTasks(cfg); err != nil {
		t.Fatal(err)
	}

	backups := queuedBackups(orch, plan.Id)
	if len(backups) != 1 || backups[0].isManaged() || backups[0].Op.GetId() != oneoffOpID {
		t.Fatalf("expected only preserved oneoff backup while scheduled backup runs, got %v", backups)
	}

	finished := now.Add(5 * time.Minute)
	scheduled.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	scheduled.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := log.Update(scheduled.Op); err != nil {
		t.Fatal(err)
	}
	orch.scheduler.handleCompletion(context.Background(), &scheduled, nil, nil)

	backups = queuedBackups(orch, plan.Id)
	var oneoffCount, defaultCount int
	for _, b := range backups {
		if b.isManaged() {
			defaultCount++
		} else if b.Op.GetId() == oneoffOpID {
			oneoffCount++
		}
	}
	if oneoffCount != 1 || defaultCount != 1 {
		t.Fatalf("after completion: expected 1 preserved oneoff and 1 next scheduled backup, got oneoff=%d default=%d",
			oneoffCount, defaultCount)
	}
}

func TestClockJumpUserCancelledRunningBackupReschedulesNextRun(t *testing.T) {
	t.Parallel()

	f := newClockJumpBackupFixture(t)
	original := proto.Clone(f.running.Op).(*v1.Operation)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
		t.Fatal(err)
	}
	if got := len(queuedBackups(f.orch, "plan1")); got != 0 {
		t.Fatalf("expected 0 queued backups while active, got %d", got)
	}

	cancelledAt := f.now.Add(2 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_USER_CANCELLED
	f.running.Op.UnixTimeEndMs = cancelledAt.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, &tasks.TaskCancelledError{}, original)

	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 {
		t.Fatalf("expected one next scheduled backup after user cancellation, got %d", len(backups))
	}
	if want := cancelledAt.Add(12 * time.Hour); !backups[0].RunAt.Equal(want) {
		t.Fatalf("next run = %v, want %v", backups[0].RunAt, want)
	}
}

func TestClockJumpWithActiveRunLoopDoesNotDuplicateBackup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	tmpDir := t.TempDir()
	fakeRestic := filepath.Join(tmpDir, "restic")
	counterFile := filepath.Join(tmpDir, "backup_calls")
	var hookCalls atomic.Int32
	script := `#!/bin/sh
case "$1" in
  snapshots)
    echo '[]'
    exit 0
    ;;
  backup)
    echo 1 >> "` + counterFile + `"
    echo '{"message_type":"summary","files_new":1,"total_files_processed":1,"total_bytes_processed":10,"data_added":10,"snapshot_id":"deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"}'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	hookStarted := make(chan struct{})
	hookRelease := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseHook := func() { releaseOnce.Do(func() { close(hookRelease) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/hook/start" {
			hookCalls.Add(1)
			startOnce.Do(func() { close(hookStarted) })
			<-hookRelease
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	now := time.Now().Truncate(time.Millisecond)
	repo := &v1.Repo{
		Id:       "repo1",
		Guid:     strings.Repeat("a", 64),
		Uri:      t.TempDir(),
		Password: "test",
	}
	plan := &v1.Plan{
		Id:    "plan1",
		Repo:  repo.Id,
		Paths: []string{t.TempDir()},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 12},
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
		},
		Hooks: []*v1.Hook{
			{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action: &v1.Hook_ActionHealthchecks{
					ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/hook"},
				},
			},
		},
	}
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "instance1",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{plan},
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	previousEnd := now.Add(-13 * time.Hour)
	if err := opLog.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: previousEnd.Add(-time.Minute).UnixMilli(),
		UnixTimeEndMs:   previousEnd.UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		orch.Run(ctx)
	}()
	t.Cleanup(func() {
		releaseHook()
		cancel()
		<-done
	})

	select {
	case <-hookStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for scheduled backup to start")
	}

	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}
	if backups := queuedBackups(orch, plan.Id); len(backups) != 0 {
		t.Fatalf("expected 0 queued backups while active backup runs, got %d", len(backups))
	}

	releaseHook()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		backups := queuedBackups(orch, plan.Id)
		if len(backups) == 1 && backups[0].RunAt.After(now.Add(11*time.Hour)) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	backups := queuedBackups(orch, plan.Id)
	if len(backups) != 1 || !backups[0].RunAt.After(now.Add(11*time.Hour)) {
		t.Fatalf("expected 1 future backup rescheduled after completion, got %v", backups)
	}
	if got := hookCalls.Load(); got != 1 {
		t.Fatalf("expected backup start hook to fire exactly once, got %d", got)
	}
	if got := backupCalls(counterFile); got != 1 {
		t.Fatalf("expected restic backup to run exactly once, got %d calls", got)
	}
}

func backupCalls(counterFile string) int {
	rawCount, err := os.ReadFile(counterFile)
	if err != nil {
		return 0
	}
	trimmed := strings.TrimSpace(string(rawCount))
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}

func TestClockJumpBackwardDoesNotDuplicateRunningBackup(t *testing.T) {
	t.Parallel()

	f := newClockJumpBackupFixture(t)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}

	// Simulate a backward wall-clock jump where resetTime is earlier than initial scheduling.
	f.orch.now = func() time.Time { return f.now.Add(-2 * time.Hour) }
	updated := proto.Clone(f.cfg).(*v1.Config)
	updated.Plans[0].Schedule.Schedule = &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}
	if err := f.orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	if backups := queuedBackups(f.orch, "plan1"); len(backups) != 0 {
		t.Fatalf("backward clock jump reset duplicated active backup: %d queued", len(backups))
	}

	finished := f.now.Add(5 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.scheduler.handleCompletion(context.Background(), &f.running, nil, nil)

	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || !backups[0].RunAt.Equal(finished.Add(24*time.Hour)) {
		t.Fatalf("expected one next backup under updated 24h plan, got %v", backups)
	}
}

func TestClockJumpBackwardDoesNotDuplicateNonBackupDefaultTask(t *testing.T) {
	t.Parallel()

	f := newClockJumpBackupFixture(t)
	var gcTask scheduledEntry
	for _, queued := range f.orch.scheduler.queue.GetAll() {
		if queued.isManaged() && queued.Task.Type() == tasks.TaskTypeCollectGarbage {
			gcTask = queued
			break
		}
	}
	if gcTask.Task == nil {
		t.Fatal("expected initial collect_garbage default task")
	}
	f.orch.scheduler.queue.Remove(gcTask)

	// Backward wall-clock jump + queue reset must not duplicate the in-flight collect_garbage task.
	f.orch.now = func() time.Time { return f.now.Add(-2 * time.Hour) }
	if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
		t.Fatal(err)
	}
	countGC := func() int {
		n := 0
		for _, queued := range f.orch.scheduler.queue.GetAll() {
			if queued.Task.Type() == tasks.TaskTypeCollectGarbage {
				n++
			}
		}
		return n
	}
	if got := countGC(); got != 0 {
		t.Fatalf("expected 0 queued collect_garbage tasks while in flight, got %d", got)
	}

	// Completing the pre-reset task reschedules exactly one collect_garbage task.
	if retried := f.orch.scheduler.handleCompletion(context.Background(), &gcTask, nil, nil); retried {
		t.Fatal("collect_garbage task unexpectedly retried")
	}
	if got := countGC(); got != 1 {
		t.Fatalf("expected 1 collect_garbage task after completion, got %d", got)
	}
}

func TestClockJumpBackwardDoesNotRestoreDeletedPlan(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "completed", err: nil},
		{name: "retry_error", err: &tasks.TaskRetryError{Err: errors.New("transient"), Backoff: func(int) time.Duration { return time.Minute }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newClockJumpBackupFixture(t)
			original := proto.Clone(f.running.Op).(*v1.Operation)
			f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
			if err := f.log.Update(f.running.Op); err != nil {
				t.Fatal(err)
			}

			f.orch.now = func() time.Time { return f.now.Add(-2 * time.Hour) }
			updated := proto.Clone(f.cfg).(*v1.Config)
			updated.Plans = nil
			if err := f.orch.applyConfig(updated); err != nil {
				t.Fatal(err)
			}

			f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
			f.running.Op.UnixTimeEndMs = f.now.Add(5 * time.Minute).UnixMilli()
			if err := f.log.Update(f.running.Op); err != nil {
				t.Fatal(err)
			}
			if retried := f.orch.scheduler.handleCompletion(context.Background(), &f.running, tc.err, original); retried {
				t.Fatal("deleted plan backup must not retry")
			}
			if backups := queuedBackups(f.orch, "plan1"); len(backups) != 0 {
				t.Fatalf("removed plan was rescheduled across backward clock jump: %d backups", len(backups))
			}
		})
	}
}

func TestClockJumpRenamedRepoRetryFallsThroughToReschedule(t *testing.T) {
	t.Parallel()

	f := newClockJumpBackupFixture(t)
	original := proto.Clone(f.running.Op).(*v1.Operation)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}

	// Rename the repo while preserving its GUID and update the plan to point at it.
	updated := proto.Clone(f.cfg).(*v1.Config)
	updated.Repos[0].Id = "repo1-renamed"
	updated.Plans[0].Repo = "repo1-renamed"
	if err := f.orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	if backups := queuedBackups(f.orch, "plan1"); len(backups) != 0 {
		t.Fatalf("expected 0 queued backups while active backup runs, got %d", len(backups))
	}

	// Simulate RunTask recording STATUS_PENDING for TaskRetryError before handleTaskCompletion.
	f.running.Op.Status = v1.OperationStatus_STATUS_PENDING
	f.running.Op.UnixTimeEndMs = f.now.Add(time.Minute).UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	retryErr := &tasks.TaskRetryError{
		Err:     errors.New("temporary failure"),
		Backoff: func(int) time.Duration { return time.Hour },
	}
	if retried := f.orch.scheduler.handleCompletion(context.Background(), &f.running, retryErr, original); retried {
		t.Fatal("expected stale-repo task not to retry directly")
	}

	f.orch.scheduler.mu.Lock()
	liveRunID, backupLive := f.orch.scheduler.liveManaged[managedKeyBackup("plan1")]
	oldRunID := f.running.runID
	f.orch.scheduler.mu.Unlock()
	if !backupLive || liveRunID == oldRunID {
		t.Fatalf("expected liveManaged entry for plan1 to advance to rescheduled backup (live=%v, liveRunID=%d, oldRunID=%d)", backupLive, liveRunID, oldRunID)
	}

	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 {
		t.Fatalf("expected 1 rescheduled backup for updated repo, got %d", len(backups))
	}
	if got := backups[0].Task.RepoID(); got != "repo1-renamed" {
		t.Fatalf("expected rescheduled backup on %q, got %q", "repo1-renamed", got)
	}
	if got := backups[0].Op.GetRepoId(); got != "repo1-renamed" {
		t.Fatalf("expected rescheduled op RepoId %q, got %q", "repo1-renamed", got)
	}
}

func TestClockJumpTwoReposSharingGUIDReschedulesCorrectRepo(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Millisecond)
	sharedGUID := strings.Repeat("b", 64)
	repo1 := &v1.Repo{Id: "repo1", Guid: sharedGUID, Uri: "/tmp/repo1"}
	repo2 := &v1.Repo{Id: "repo2", Guid: sharedGUID, Uri: "/tmp/repo2"}
	plan := &v1.Plan{
		Id:    "plan1",
		Repo:  repo2.Id,
		Paths: []string{"/tmp/backup"},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 12},
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
		},
	}
	cfg := config.NewDefaultConfig()
	cfg.Instance = "instance1"
	cfg.Repos = []*v1.Repo{repo1, repo2}
	cfg.Plans = []*v1.Plan{plan}

	log, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	previousEnd := now.Add(-13 * time.Hour)
	if err := log.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          repo2.Id,
		RepoGuid:        sharedGUID,
		PlanId:          plan.Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: previousEnd.Add(-time.Minute).UnixMilli(),
		UnixTimeEndMs:   previousEnd.UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	mgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	orch, err := NewOrchestrator("", mgr, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	queued := queuedBackups(orch, plan.Id)
	if len(queued) != 1 {
		t.Fatalf("expected 1 queued backup, got %d", len(queued))
	}
	running := queued[0]
	orch.scheduler.queue.Remove(running)

	running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := log.Update(running.Op); err != nil {
		t.Fatal(err)
	}
	if err := orch.ScheduleDefaultTasks(cfg); err != nil {
		t.Fatal(err)
	}
	if got := len(queuedBackups(orch, plan.Id)); got != 0 {
		t.Fatalf("expected 0 queued backups while active, got %d", got)
	}

	finished := now.Add(5 * time.Minute)
	running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := log.Update(running.Op); err != nil {
		t.Fatal(err)
	}
	orch.scheduler.handleCompletion(context.Background(), &running, nil, nil)

	backups := queuedBackups(orch, plan.Id)
	if len(backups) != 1 {
		t.Fatalf("expected 1 rescheduled backup, got %d", len(backups))
	}
	if got := backups[0].Task.RepoID(); got != repo2.Id {
		t.Fatalf("expected rescheduled backup on %q, got %q", repo2.Id, got)
	}
	if !backups[0].RunAt.Equal(finished.Add(12 * time.Hour)) {
		t.Fatalf("next run = %v, want %v", backups[0].RunAt, finished.Add(12*time.Hour))
	}
}

func TestQueueResetCancelQueuedRetryClearsPendingBackup(t *testing.T) {
	t.Parallel()

	f := newClockJumpBackupFixture(t)
	original := proto.Clone(f.running.Op).(*v1.Operation)
	f.running.Op.Status = v1.OperationStatus_STATUS_INPROGRESS
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	if err := f.orch.ScheduleDefaultTasks(f.cfg); err != nil {
		t.Fatal(err)
	}

	retryErr := &tasks.TaskRetryError{
		Err:     errors.New("temporary failure"),
		Backoff: func(int) time.Duration { return time.Hour },
	}
	if !f.orch.scheduler.handleCompletion(context.Background(), &f.running, retryErr, original) {
		t.Fatal("expected active backup to be retried")
	}

	oldID := f.running.Op.GetId()
	if err := f.orch.CancelOperation(oldID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}

	f.orch.scheduler.mu.Lock()
	liveRunID, backupLive := f.orch.scheduler.liveManaged[managedKeyBackup("plan1")]
	oldRunID := f.running.runID
	f.orch.scheduler.mu.Unlock()

	if !backupLive || liveRunID == oldRunID {
		t.Fatalf("expected only new rescheduled backup live (backupLive=%v, liveRunID=%d, oldRunID=%d)", backupLive, liveRunID, oldRunID)
	}

	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || backups[0].Op.GetId() == oldID {
		t.Fatalf("expected 1 new rescheduled backup after cancel, got %v", backups)
	}
}
