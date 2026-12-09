package orchestrator

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/rusticinstaller"
	"github.com/garethgeorge/backrest/test/helpers"
	"google.golang.org/protobuf/proto"
)

func TestRefreshConfigInvalidatesCachedRepoOrchestrator(t *testing.T) {
	t.Parallel()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	oldURI := t.TempDir()
	newURI := t.TempDir()

	configMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  4,
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id:       "repo1",
						Guid:     guid,
						Uri:      oldURI,
						Password: "test",
						Flags:    []string{"--no-cache"},
					},
				},
			},
		},
	}

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	orch, err := NewOrchestrator(resticBin, configMgr, newTestOpLog(t), nil)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}

	oldOrch, err := orch.GetRepoOrchestrator("repo1")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(old) error = %v", err)
	}
	if oldOrch.Config().GetUri() != oldURI {
		t.Fatalf("expected initial URI %q, got %q", oldURI, oldOrch.Config().GetUri())
	}

	if err := configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		updated := proto.Clone(cfg).(*v1.Config)
		updated.Repos[0].Uri = newURI
		return updated, nil
	}); err != nil {
		t.Fatalf("configMgr.Transform() error = %v", err)
	}

	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig() error = %v", err)
	}

	newOrch, err := orch.GetRepoOrchestrator("repo1")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(new) error = %v", err)
	}
	if newOrch == oldOrch {
		t.Fatalf("expected RefreshConfig to evict cached RepoOrchestrator")
	}
	if newOrch.Config().GetUri() != newURI {
		t.Fatalf("expected refreshed URI %q, got %q", newURI, newOrch.Config().GetUri())
	}
}

func TestPausePlan(t *testing.T) {
	t.Parallel()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	baseTime := time.Date(2025, 1, 1, 10, 15, 0, 0, time.UTC)
	clock := newFakeClock(baseTime)
	getNow, setNow := clock.Now, clock.Set

	makeCfg := func(includeRemoved bool) *v1.Config {
		plans := []*v1.Plan{
			{
				Id:    "cron-plan",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			{
				Id:    "interval-last-run",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
					Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
			},
			{
				Id:    "interval-local",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
					Clock:    v1.Schedule_CLOCK_LOCAL,
				},
			},
		}
		if includeRemoved {
			plans = append(plans, &v1.Plan{
				Id:    "removed-plan",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			})
		}
		return &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "pause-test",
			Repos: []*v1.Repo{
				{
					Id:       "repo1",
					Guid:     guid,
					Uri:      t.TempDir(),
					Password: "test",
				},
			},
			Plans: plans,
		}
	}

	cfg := makeCfg(true)
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	// Seed a prior completed backup for interval-last-run at 09:00Z.
	if err := opLog.Add(&v1.Operation{
		InstanceId:      "pause-test",
		RepoId:          "repo1",
		RepoGuid:        guid,
		PlanId:          "interval-last-run",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: baseTime.Add(-75 * time.Minute).UnixMilli(),
		UnixTimeEndMs:   baseTime.Add(-75 * time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}); err != nil {
		t.Fatal(err)
	}

	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	orch, err := NewOrchestratorWithEngines(nil, cfgMgr, opLog, ls, WithClock(getNow))
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines: %v", err)
	}

	pendingBackupRunAt := func(planID string) []time.Time {
		t.Helper()
		var times []time.Time
		if err := opLog.Query(oplog.Query{}.SetPlanID(planID), func(op *v1.Operation) error {
			if op.Status == v1.OperationStatus_STATUS_PENDING && op.GetOperationBackup() != nil {
				times = append(times, time.UnixMilli(op.UnixTimeStartMs).UTC())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return times
	}

	// Unknown plan must return ErrPlanNotFound.
	if _, err := orch.PausePlan("does-not-exist", time.Hour); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound for unknown plan, got %v", err)
	}

	// Initial cron backup is queued for 11:00Z.
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected initial cron pending run at 11:00Z, got %v", got)
	}

	// Pause cron-plan for 2 hours -> pausedUntil 12:15Z -> next cron tick is 13:00Z.
	state, err := orch.PausePlan("cron-plan", 2*time.Hour)
	if err != nil {
		t.Fatalf("PausePlan(cron-plan, 2h): %v", err)
	}
	wantPauseUntil := baseTime.Add(2 * time.Hour)
	if state.PausedPlansUntilMs["cron-plan"] != wantPauseUntil.UnixMilli() {
		t.Fatalf("expected paused_until_ms=%d, got %v", wantPauseUntil.UnixMilli(), state.PausedPlansUntilMs)
	}
	if state.ServerTimeMs != baseTime.UnixMilli() || state.ServerTimezone == "" {
		t.Fatalf("expected ServerTimeMs=%d and non-empty ServerTimezone, got %+v", baseTime.UnixMilli(), state)
	}
	rtState := orch.RuntimeState()
	if rtState.PausedPlansUntilMs["cron-plan"] != wantPauseUntil.UnixMilli() || rtState.ServerTimeMs != baseTime.UnixMilli() || rtState.ServerTimezone == "" {
		t.Fatalf("unexpected RuntimeState(): %+v", rtState)
	}
	// Check ServerTimezoneOffsetSeconds matches baseTime.Zone().
	_, wantOffset := baseTime.Zone()
	if rtState.ServerTimezoneOffsetSeconds != int32(wantOffset) {
		t.Fatalf("expected ServerTimezoneOffsetSeconds=%d, got %d", wantOffset, rtState.ServerTimezoneOffsetSeconds)
	}
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected paused cron pending run at 13:00Z, got %v", got)
	}

	// Manual one-off backup still schedules immediately while paused.
	cronPlan := config.FindPlan(cfg, "cron-plan")
	repoProto := config.FindRepo(cfg, "repo1")
	oneoffID, err := orch.ScheduleTask(tasks.NewOneoffBackupTask(repoProto, cronPlan, getNow(), false), tasks.TaskPriorityInteractive)
	if err != nil || oneoffID == 0 {
		t.Fatalf("expected one-off backup while paused to schedule, id=%d err=%v", oneoffID, err)
	}
	oneoffOp, err := opLog.Get(oneoffID)
	if err != nil || oneoffOp.UnixTimeStartMs != baseTime.UnixMilli() {
		t.Fatalf("expected one-off backup at %v, got %+v err=%v", baseTime, oneoffOp, err)
	}
	if err := orch.CancelOperation(oneoffID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation(oneoff): %v", err)
	}

	// Interval CLOCK_LAST_RUN_TIME (last ran 09:00Z -> due 10:00Z) paused 2h -> clamped to pausedUntil 12:15Z.
	if _, err := orch.PausePlan("interval-last-run", 2*time.Hour); err != nil {
		t.Fatalf("PausePlan(interval-last-run): %v", err)
	}
	if got := pendingBackupRunAt("interval-last-run"); len(got) != 1 || !got[0].Equal(wantPauseUntil) {
		t.Fatalf("expected interval-last-run pending run at %v, got %v", wantPauseUntil, got)
	}

	// Interval CLOCK_LOCAL paused 30m stays at 11:15Z (1h > 30m); paused 2h clamps to 12:15Z.
	if _, err := orch.PausePlan("interval-local", 30*time.Minute); err != nil {
		t.Fatalf("PausePlan(interval-local, 30m): %v", err)
	}
	if got := pendingBackupRunAt("interval-local"); len(got) != 1 || !got[0].Equal(baseTime.Add(time.Hour)) {
		t.Fatalf("expected interval-local pending run to remain 11:15Z, got %v", got)
	}
	if _, err := orch.PausePlan("interval-local", 2*time.Hour); err != nil {
		t.Fatalf("PausePlan(interval-local, 2h): %v", err)
	}
	if got := pendingBackupRunAt("interval-local"); len(got) != 1 || !got[0].Equal(wantPauseUntil) {
		t.Fatalf("expected interval-local pending run clamped to %v, got %v", wantPauseUntil, got)
	}

	// Config reload preserves active pause for surviving plan and prunes removed-plan.
	if _, err := orch.PausePlan("removed-plan", time.Hour); err != nil {
		t.Fatalf("PausePlan(removed-plan): %v", err)
	}
	if err := orch.applyConfig(makeCfg(false)); err != nil {
		t.Fatalf("applyConfig(without removed-plan): %v", err)
	}
	reloadedStates := orch.RuntimeState().PausedPlansUntilMs
	if _, ok := reloadedStates["removed-plan"]; ok {
		t.Fatalf("expected deleted plan pause to be pruned on reload, got %v", reloadedStates)
	}
	if reloadedStates["cron-plan"] != wantPauseUntil.UnixMilli() {
		t.Fatalf("expected cron-plan pause preserved across reload, got %v", reloadedStates)
	}

	// Resume clears pause and immediately restores 11:00Z tick.
	resumedState, err := orch.PausePlan("cron-plan", 0)
	if err != nil {
		t.Fatalf("PausePlan(cron-plan, 0): %v", err)
	}
	if _, ok := resumedState.PausedPlansUntilMs["cron-plan"]; ok {
		t.Fatalf("expected cron-plan removed from pause states on resume, got %v", resumedState.PausedPlansUntilMs)
	}
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected resumed cron pending run back at 11:00Z, got %v", got)
	}

	// Advance clock past interval pauses -> auto-expiry clears them and reschedules normally.
	setNow(baseTime.Add(3 * time.Hour)) // 13:15Z
	if !orch.PlanPausedUntil("interval-local").IsZero() {
		t.Fatalf("expected expired pause to return zero time")
	}
	if got := orch.RuntimeState().PausedPlansUntilMs; len(got) != 0 {
		t.Fatalf("expected all pauses expired and empty, got %v", got)
	}
	if err := orch.applyConfig(makeCfg(false)); err != nil {
		t.Fatalf("applyConfig after expiry: %v", err)
	}
	if got := pendingBackupRunAt("cron-plan"); len(got) != 1 || !got[0].Equal(time.Date(2025, 1, 1, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected cron run at 14:00Z after clock advance, got %v", got)
	}
}

type runningBackupFixture struct {
	orch    *Orchestrator
	cfg     *v1.Config
	log     *oplog.OpLog
	running run
	now     time.Time
}

func newRunningBackupFixture(t *testing.T) runningBackupFixture {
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
	var running run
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
	orch.sched.queue.Remove(running) // The task has left the queue and is running.
	return runningBackupFixture{orch: orch, cfg: cfg, log: log, running: running, now: now}
}

func queuedBackups(orch *Orchestrator, planID string) []run {
	var backups []run
	for _, queued := range orch.sched.queue.GetAll() {
		if queued.Task.Type() == tasks.TaskTypeBackup && queued.Task.PlanID() == planID {
			backups = append(backups, queued)
		}
	}
	return backups
}

func TestResetNextBackupUsesNewSchedule(t *testing.T) {
	t.Parallel()
	f := newRunningBackupFixture(t)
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
	f.orch.sched.done(&f.running, nil)
	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || !backups[0].RunAt.Equal(finished.Add(24*time.Hour)) {
		t.Fatalf("expected one backup under updated 24h plan, got %v", backups)
	}
}

func TestRunLoopDoesNotDuplicateBackupOnReset(t *testing.T) {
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

	if err := orch.resetSchedule(); err != nil {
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

func TestRetryAfterRepoRenameSchedulesOnRenamedRepo(t *testing.T) {
	t.Parallel()

	f := newRunningBackupFixture(t)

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
	if retried := f.orch.sched.done(&f.running, retryErr); retried {
		t.Fatal("expected stale-repo task not to retry directly")
	}

	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 {
		t.Fatalf("expected 1 rescheduled backup for updated repo, got %d", len(backups))
	}
	if j := backups[0].job; j == nil || j.current != backups[0].seq || f.orch.sched.jobs[j.def.key] != j {
		t.Fatalf("plan1 job's in-flight run is not the rescheduled backup")
	}
	if got := backups[0].Task.RepoID(); got != "repo1-renamed" {
		t.Fatalf("expected rescheduled backup on %q, got %q", "repo1-renamed", got)
	}
	if got := backups[0].Op.GetRepoId(); got != "repo1-renamed" {
		t.Fatalf("expected rescheduled op RepoId %q, got %q", "repo1-renamed", got)
	}
}

func TestResetWithReposSharingGUIDSchedulesPlansRepo(t *testing.T) {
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
	orch.sched.queue.Remove(running)

	if err := orch.resetSchedule(); err != nil {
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
	orch.sched.done(&running, nil)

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

func TestQueuedOneoffTasksSurviveReset(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	plan2 := makeTestPlan("plan2", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1, plan2},
	}

	orch, opLog, cfgMgr := newTestOrch(t, cfg, "")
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
	if err := orch.resetSchedule(); err != nil {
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
	queued := orch.sched.queue.GetAll()
	defaultCount := 0
	for _, c := range queued {
		if c.job != nil {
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

func TestQueuedOneoffTaskCancelledWhenTargetRemoved(t *testing.T) {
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

	orch, opLog, _ := newTestOrch(t, cfg, "")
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
			// Like the real restore/forget-snapshot tasks, needs only the snapshot.
			TaskPlanOptional: true,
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
			// Like the real restore/forget-snapshot tasks, needs only the snapshot.
			TaskPlanOptional: true,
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

	orch, opLog, _ := newTestOrch(t, cfg, "")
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
	for _, c := range orch.sched.queue.GetAll() {
		if c.job != nil && c.Task.Type() == tasks.TaskTypeBackup && c.Op != nil {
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
	if err := orch.resetSchedule(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}
	defaultBackups := 0
	for _, c := range orch.sched.queue.GetAll() {
		if c.Task.Type() == tasks.TaskTypeBackup && c.job != nil {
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

func TestRetriedOneoffTaskSurvivesReset(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, _ := newTestOrch(t, cfg, "")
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
	if err := orch.resetSchedule(); err != nil {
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

func TestBuiltinOneoffTasksSurviveReset(t *testing.T) {
	t.Parallel()

	repo1 := makeTestRepo(t, "repo1")
	plan1 := makeTestPlan("plan1", repo1.Id)
	cfg := &v1.Config{
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
		Plans:    []*v1.Plan{plan1},
	}

	orch, _, _ := newTestOrch(t, cfg, "")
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
		{"force_check", tasks.NewOneoffCheckTask(repo1, time.Now()), tasks.TaskPriorityInteractive},
		{"force_prune", tasks.NewOneoffPruneTask(repo1, time.Now()), tasks.TaskPriorityInteractive | tasks.TaskPriorityPrune},
		{"force_forget", tasks.NewOneoffRepoForgetTask(repo1, time.Now()), tasks.TaskPriorityInteractive | tasks.TaskPriorityForget},
		{"force_stats", tasks.NewOneoffStatsTask(repo1, time.Now()), tasks.TaskPriorityInteractive | tasks.TaskPriorityStats},
		{"followup_stats", tasks.NewStatsTask(repo1), tasks.TaskPriorityStats},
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
	if err := orch.resetSchedule(); err != nil {
		t.Fatalf("resetSchedule: %v", err)
	}
	if cbCount.Load() != 0 {
		t.Fatalf("expected 0 callbacks fired when repo/plan still exist, got %d", cbCount.Load())
	}

	// Verify all preserved non-default tasks are still present in taskQueue.
	nonDefault := 0
	for _, c := range orch.sched.queue.GetAll() {
		if c.job == nil {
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

func TestRunExecutesScheduledTask(t *testing.T) {
	t.Parallel()

	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	orch, _, _ := newTestOrch(t, nil, "")

	var wg sync.WaitGroup
	wg.Add(1)
	task := newFakeFuncTask(
		func() error {
			wg.Done()
			cancel()
			return nil
		},
		func(t time.Time) *time.Time {
			t = t.Add(10 * time.Millisecond)
			return &t
		},
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		orch.Run(ctx)
	}()

	// Act
	orch.ScheduleTask(task, tasks.TaskPriorityDefault)

	// Assert passes if all tasks run and the orchestrator exists when cancelled.
	wg.Wait()
}

func TestRunRetriesTask(t *testing.T) {
	t.Parallel()

	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	orch, _, _ := newTestOrch(t, nil, "")

	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()
		orch.Run(ctx)
	}()

	// Act
	count := 0
	ranTimes := 0

	orch.ScheduleTask(newFakeFuncTask(
		func() error {
			ranTimes += 1
			if ranTimes == 10 {
				cancel()
			}
			return &tasks.TaskRetryError{
				Err:     errors.New("retry please"),
				Backoff: func(attempt int) time.Duration { return 0 },
			}
		},
		func(t time.Time) *time.Time {
			count += 1
			return &t
		},
	), tasks.TaskPriorityDefault)

	wg.Wait()

	if count != 1 {
		t.Errorf("expected 1 Next calls because this test covers retries, got %d", count)
	}

	if ranTimes != 10 {
		t.Errorf("expected 10 Run calls, got %d", ranTimes)
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	t.Parallel()

	// Arrange
	orch, _, _ := newTestOrch(t, nil, "")
	ctx, cancel := context.WithCancel(context.Background())

	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	// Act
	orch.Run(ctx)
}

func TestRunWaitsUntilRunIsDue(t *testing.T) {
	t.Parallel()

	// Arrange
	orch, _, _ := newTestOrch(t, nil, "")
	orch.sched.queue.Reset()

	ran := make(chan struct{})
	didRun := false
	orch.ScheduleTask(newFakeFuncTask(
		func() error {
			close(ran)
			return nil
		},
		func(t time.Time) *time.Time {
			if didRun {
				return nil
			}
			t = t.Add(100 * time.Millisecond)
			didRun = true
			return &t
		},
	), tasks.TaskPriorityDefault)

	// Act
	go orch.Run(context.Background())

	// Assert
	select {
	case <-time.NewTimer(20 * time.Millisecond).C:
	case <-ran:
		t.Errorf("expected task to not run yet")
	}

	// Schedule another task just to trigger a queue refresh
	orch.ScheduleTask(newFakeFuncTask(
		func() error {
			t.Errorf("should never run")
			return nil
		},
		func(now time.Time) *time.Time {
			at := now.Add(1000 * time.Second)
			return &at
		},
	), tasks.TaskPriorityDefault)

	select {
	case <-time.NewTimer(200 * time.Millisecond).C:
		t.Errorf("expected task to run")
	case <-ran:
	}
}

func TestPauseWhileBackupRunningSchedulesOnceOnCompletion(t *testing.T) {
	t.Parallel()
	f := newRunningBackupFixture(t)

	for _, d := range []time.Duration{time.Hour, 0} { // pause, then unpause.
		if _, err := f.orch.PausePlan("plan1", d); err != nil {
			t.Fatalf("PausePlan(%v): %v", d, err)
		}
		if got := len(queuedBackups(f.orch, "plan1")); got != 0 {
			t.Fatalf("PausePlan(%v) queued a backup while one runs: %d", d, got)
		}
	}

	finished := f.now.Add(5 * time.Minute)
	f.running.Op.Status = v1.OperationStatus_STATUS_SUCCESS
	f.running.Op.UnixTimeEndMs = finished.UnixMilli()
	if err := f.log.Update(f.running.Op); err != nil {
		t.Fatal(err)
	}
	f.orch.sched.done(&f.running, nil)
	backups := queuedBackups(f.orch, "plan1")
	if len(backups) != 1 || !backups[0].RunAt.Equal(finished.Add(12*time.Hour)) {
		t.Fatalf("want one next backup at %v, got %v", finished.Add(12*time.Hour), backups)
	}
}

func TestMixedResticAndRusticRepos(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("find restic binary: %v", err)
	}
	rusticBin := helpers.RusticBinary(t)

	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "data.txt"), []byte("orchestrator test\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "mixed-inst",
		Repos: []*v1.Repo{
			{
				Id:             "restic-repo",
				Engine:         v1.Repo_ENGINE_RESTIC,
				Uri:            filepath.Join(tmp, "restic-repo"),
				Password:       "pw1",
				Flags:          []string{"--no-cache"},
				AutoInitialize: true,
			},
			{
				Id:             "rustic-repo",
				Engine:         v1.Repo_ENGINE_RUSTIC,
				Uri:            filepath.Join(tmp, "rustic-repo"),
				Password:       "pw2",
				Flags:          []string{"--no-cache"},
				AutoInitialize: true,
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "rustic-plan",
				Repo:  "rustic-repo",
				Paths: []string{srcDir},
			},
		},
	}

	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	engines := repo.NewEngineRegistry().
		Register(repo.EngineRestic, repo.EngineConfig{
			BinPath:      resticBin,
			VersionProbe: resticinstaller.GetResticVersion,
		}).
		Register(repo.EngineRustic, repo.EngineConfig{
			BinPath:      rusticBin,
			VersionProbe: rusticinstaller.GetRusticVersion,
		})
	orch, err := NewOrchestratorWithEngines(engines, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines() error = %v", err)
	}

	caps := orch.Capabilities()
	if len(caps.Engines) != 2 {
		t.Fatalf("expected 2 engines in Capabilities, got %+v", caps.Engines)
	}
	for _, ei := range caps.Engines {
		if !ei.Available || ei.Version == "" {
			t.Fatalf("expected engine %v available with version, got %+v", ei.Engine, ei)
		}
	}

	updatedCfg, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range updatedCfg.Repos {
		if r.Guid == "" || !r.AutoInitialize {
			t.Fatalf("expected repo %q initialized with guid and AutoInitialize=true preserved, got %+v", r.Id, r)
		}
	}

	rusticRepo := config.FindRepo(updatedCfg, "rustic-repo")
	rusticPlan := config.FindPlan(updatedCfg, "rustic-plan")
	ctx := context.Background()

	// Run a one-off backup task and a stats task through Orchestrator.RunTask.
	st, err := orch.NewRun(tasks.NewOneoffBackupTask(rusticRepo, rusticPlan, time.Now(), false), time.Now())
	if err != nil {
		t.Fatalf("NewRun(backup) error = %v", err)
	}
	if err := orch.RunTask(ctx, st); err != nil {
		t.Fatalf("RunTask(backup) error = %v", err)
	}

	statsTask, err := orch.NewRun(tasks.NewOneoffStatsTask(rusticRepo, time.Now()), time.Now())
	if err != nil {
		t.Fatalf("NewRun(stats) error = %v", err)
	}
	if err := orch.RunTask(ctx, statsTask); err != nil {
		t.Fatalf("RunTask(stats) error = %v", err)
	}
}

func TestRusticDisabledReturnsClearError(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("find restic binary: %v", err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "disabled-inst",
		Repos: []*v1.Repo{
			{
				Id:       "rustic-repo",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Engine:   v1.Repo_ENGINE_RUSTIC,
				Uri:      t.TempDir(),
				Password: "pw",
			},
		},
	}

	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{
		BinPath:      resticBin,
		VersionProbe: resticinstaller.GetResticVersion,
	})
	orch, err := NewOrchestratorWithEngines(engines, cfgMgr, newTestOpLog(t), nil)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines() error = %v", err)
	}

	caps := orch.Capabilities()
	var sawRustic bool
	for _, ei := range caps.Engines {
		if ei.Engine == v1.Repo_ENGINE_RUSTIC {
			sawRustic = true
			if ei.Available {
				t.Fatalf("expected rustic capability Available=false when rusticBin empty")
			}
		}
	}
	if !sawRustic {
		t.Fatalf("expected ENGINE_RUSTIC entry in Capabilities()")
	}

	_, err = orch.GetRepoOrchestrator("rustic-repo")
	if err == nil || !strings.Contains(err.Error(), "--enable-rustic") {
		t.Fatalf("expected clear --enable-rustic error, got %v", err)
	}
}

func TestValidateTaskForConfig(t *testing.T) {
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	cfg := &v1.Config{
		Repos: []*v1.Repo{repo},
		Plans: []*v1.Plan{{Id: "plan1", Repo: "repo1"}},
	}
	task := func(repo *v1.Repo, planID string, planOptional bool) tasks.Task {
		return &tasks.GenericOneoffTask{BaseTask: tasks.BaseTask{TaskType: "t", TaskRepo: repo, TaskPlanID: planID, TaskPlanOptional: planOptional}}
	}
	for _, tc := range []struct {
		name string
		task tasks.Task
		want error
	}{
		{"plan task", task(repo, "plan1", false), nil},
		{"system task", task(repo, tasks.PlanForSystemTasks, false), nil},
		{"unassociated task", task(repo, tasks.PlanForUnassociatedOperations, false), nil},
		{"no repo or plan", task(nil, "", false), nil},
		{"repo removed", task(&v1.Repo{Id: "gone"}, "", false), ErrRepoNotFound},
		{"repo replaced (guid changed)", task(&v1.Repo{Id: "repo1", Guid: "other"}, "", false), ErrRepoNotFound},
		{"plan removed", task(repo, "gone", false), ErrPlanNotFound},
		{"plan removed, plan optional", task(repo, "gone", true), nil},
		{"plan moved to another repo", task(&v1.Repo{Id: "repo2"}, "plan1", false), ErrRepoNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateTaskForConfig(tc.task, cfg); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("validateTaskForConfig = %v, want %v", err, tc.want)
			}
		})
	}
	if err := validateTaskForConfig(task(repo, "plan1", false), nil); err == nil {
		t.Fatal("no config: want an error")
	}
}

// FuzzJobsForConfig checks, for random configs, that every job is keyed
// uniquely, that remote repos get no repo jobs, and that every job's task
// passes the target check against the config it came from.
func FuzzJobsForConfig(f *testing.F) {
	f.Add([]byte{3, 1, 0, 2, 1, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) == 0 {
			return
		}
		cfg := &v1.Config{Instance: "instance1"}
		nRepos := int(b[0])%3 + 1
		for i := 0; i < nRepos; i++ {
			r := &v1.Repo{Id: fmt.Sprintf("repo%d", i), Guid: fmt.Sprintf("guid%d", i)}
			if i+1 < len(b) && b[i+1]%2 == 1 {
				r.OriginInstanceId = "remote"
			}
			cfg.Repos = append(cfg.Repos, r)
		}
		for i, x := range b[min(len(b), nRepos+1):] {
			cfg.Plans = append(cfg.Plans, &v1.Plan{Id: fmt.Sprintf("plan%d", i), Repo: fmt.Sprintf("repo%d", int(x)%nRepos)})
		}

		o := &Orchestrator{}
		defs, err := o.jobsForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[jobKey]bool{}
		for _, d := range defs {
			if seen[d.key] {
				t.Fatalf("duplicate job key %v", d.key)
			}
			seen[d.key] = true
			if d.key.taskType != d.task.Type() {
				t.Fatalf("job %v has a %s task", d.key, d.task.Type())
			}
			if r := config.FindRepo(cfg, d.key.repoID); r != nil && r.OriginInstanceId != "" {
				t.Fatalf("remote repo %q got job %v", r.Id, d.key)
			}
			if err := validateTaskForConfig(d.task, cfg); err != nil {
				t.Fatalf("job %v fails the target check for its own config: %v", d.key, err)
			}
		}
		if want := 1 + len(cfg.Plans); len(defs) < want {
			t.Fatalf("got %d jobs, want at least %d (gc + one backup per plan)", len(defs), want)
		}
	})
}
