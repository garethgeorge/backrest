package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/garethgeorge/backrest/pkg/restic"
	"google.golang.org/protobuf/proto"
)

type backoffSnapshot struct {
	seen           bool
	opID           int64
	status         v1.OperationStatus
	unixTimeEnd    int64
	displayMessage string
	taskLogref     string
	taskLog        string
	taskLogErr     error
	outputLogref   string
	outputLog      string
	outputLogErr   error
	errorCode      int32
	errorMessage   string
	repoURI        string
	ownedLogs      []string
	ownedLogsErr   error
}

func captureBackoffSnapshot(op *v1.Operation, ls *logstore.LogStore) backoffSnapshot {
	initOp := op.GetOperationInitialize()
	snap := backoffSnapshot{
		seen:           true,
		opID:           op.Id,
		status:         op.Status,
		unixTimeEnd:    op.UnixTimeEndMs,
		displayMessage: op.DisplayMessage,
		taskLogref:     op.Logref,
		outputLogref:   initOp.GetOutputLogref(),
		errorCode:      initOp.GetErrorCode(),
		errorMessage:   initOp.GetErrorMessage(),
		repoURI:        initOp.GetRepositoryUri(),
	}
	if snap.taskLogref != "" {
		snap.taskLog, snap.taskLogErr = readLogStore(ls, snap.taskLogref)
	}
	if snap.outputLogref != "" {
		snap.outputLog, snap.outputLogErr = readLogStore(ls, snap.outputLogref)
	}
	snap.ownedLogs, snap.ownedLogsErr = ls.FindLogsWithParent(op.Id)
	return snap
}

func readLogStore(ls *logstore.LogStore, id string) (string, error) {
	rc, err := ls.Open(id)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func queuedInitTasks(orch *Orchestrator, repoID string) []*jobHandle {
	var out []*jobHandle
	for _, c := range orch.queue.GetAll() {
		if c.Task != nil && c.Task.Type() == tasks.TaskTypeInitialize && (repoID == "" || c.Task.RepoID() == repoID) {
			out = append(out, c)
		}
	}
	return out
}

func TestStartupNonBlockingWithOfflinePendingRepos(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	dir := t.TempDir()
	invokedMarker := filepath.Join(dir, "invoked")
	fakeRestic := filepath.Join(dir, "restic")
	script := "#!/bin/sh\necho invoked > \"" + invokedMarker + "\"\nsleep 30\nexit 1\n"
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "nonblock-inst",
		Repos: []*v1.Repo{
			{Id: "offline-auto", Uri: "sftp:offline1:/repo", Password: "pw", AutoInitialize: true},
			{Id: "offline-manual", Uri: "sftp:offline2:/repo", Password: "pw", AutoInitialize: false},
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

	start := time.Now()
	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("NewOrchestrator blocked on offline pending repos for %v", elapsed)
	}
	if _, err := os.Stat(invokedMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected restic NOT to be invoked during startup, stat err=%v", err)
	}

	if got := len(queuedInitTasks(orch, "offline-auto")); got != 1 {
		t.Fatalf("expected 1 queued init task for offline-auto, got %d", got)
	}
	if got := len(queuedInitTasks(orch, "offline-manual")); got != 1 {
		t.Fatalf("expected 1 queued init task for offline-manual, got %d", got)
	}
}

func TestPendingInitializeBackoffReusesSingleOpWithErrorAndOutputLogref(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	const wantGUID = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "init_count")
	initedMarker := filepath.Join(dir, "inited")
	snapshotsMarker := filepath.Join(dir, "snapshots_called")
	fakeRestic := filepath.Join(dir, "restic")

	// Fake restic:
	// - cat config: exit 10 (ErrRepoNotFound) until init succeeds, then print valid JSON with wantGUID.
	// - init: fail on attempts 1 & 2 with output written to stdout, succeed on attempt 3.
	// - snapshots: record invocation and return [].
	script := `#!/bin/sh
cmd="$1"
case "$cmd" in
  cat)
    if [ -f "` + initedMarker + `" ]; then
      echo '{"id":"` + wantGUID + `","version":2}'
      exit 0
    fi
    echo "Fatal: unable to open config file: stat /config: no such file or directory" >&2
    exit 10
    ;;
  init)
    n=0
    if [ -f "` + counterFile + `" ]; then
      n=$(cat "` + counterFile + `")
    fi
    n=$((n + 1))
    echo "$n" > "` + counterFile + `"
    if [ "$n" -lt 3 ]; then
      echo "transient init output attempt $n"
      echo "backend unavailable attempt $n" >&2
      exit 1
    fi
    touch "` + initedMarker + `"
    echo '{"id":"` + wantGUID + `","repository":"flaky-repo","message_type":"initialized"}'
    exit 0
    ;;
  snapshots)
    echo called > "` + snapshotsMarker + `"
    echo "[]"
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

	repoDir := t.TempDir()
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "retry-inst",
		Repos: []*v1.Repo{
			{Id: "flaky-repo", Uri: repoDir, Password: "pw", AutoInitialize: true},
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

	var obsMu sync.Mutex
	var observedOpIDs = map[int64]bool{}
	var attempt1, attempt2 backoffSnapshot
	sub := opLog.Subscribe()
	subDone := make(chan struct{})
	go func() {
		defer close(subDone)
		for ev := range sub.Events() {
			obsMu.Lock()
			for _, op := range ev.Ops {
				if op.GetOperationInitialize() == nil {
					continue
				}
				observedOpIDs[op.Id] = true
				if op.Status != v1.OperationStatus_STATUS_PENDING {
					continue
				}
				if !attempt1.seen &&
					strings.Contains(op.DisplayMessage, "waiting for retry (attempt 1)") &&
					strings.Contains(op.DisplayMessage, "next retry in 40ms") {
					attempt1 = captureBackoffSnapshot(op, ls)
				}
				if !attempt2.seen &&
					strings.Contains(op.DisplayMessage, "waiting for retry (attempt 2)") &&
					strings.Contains(op.DisplayMessage, "next retry in 80ms") {
					attempt2 = captureBackoffSnapshot(op, ls)
				}
			}
			obsMu.Unlock()
		}
	}()
	t.Cleanup(func() {
		opLog.Unsubscribe(sub)
		<-subDone
	})

	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls, withTestInitBackoff(40*time.Millisecond, 500*time.Millisecond))
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	ctx := startTestOrchestrator(t, orch)

	testutil.Try(t, ctx, func() error {
		r := config.FindRepo(orch.Config(), "flaky-repo")
		if r == nil || r.Guid != wantGUID {
			return errors.New("waiting for flaky-repo activation")
		}
		if _, err := os.Stat(snapshotsMarker); err != nil {
			return errors.New("waiting for IndexSnapshots execution after activation")
		}
		var succeeded bool
		if err := opLog.Query(oplog.Query{}.SetRepoGUID(wantGUID), func(op *v1.Operation) error {
			if op.GetOperationInitialize() != nil && op.Status == v1.OperationStatus_STATUS_SUCCESS {
				succeeded = true
			}
			return nil
		}); err != nil {
			return err
		}
		if !succeeded {
			return errors.New("waiting for OperationInitialize STATUS_SUCCESS")
		}
		return nil
	})

	var allInitOps []*v1.Operation
	if err := opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
		if op.GetOperationInitialize() != nil {
			allInitOps = append(allInitOps, op)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(allInitOps) != 1 {
		t.Fatalf("expected exactly 1 OperationInitialize row reused in-place, got %d", len(allInitOps))
	}
	finalOp := allInitOps[0]

	obsMu.Lock()
	gotIDCount := len(observedOpIDs)
	gotAttempt1 := attempt1
	gotAttempt2 := attempt2
	obsMu.Unlock()

	if gotIDCount != 1 {
		t.Fatalf("expected single OperationInitialize ID across all retries, saw %d distinct IDs", gotIDCount)
	}
	if !gotAttempt1.seen || !gotAttempt2.seen {
		t.Fatalf("expected exponential backoff attempts 1 (40ms) and 2 (80ms) in DisplayMessage, got attempt1=%v attempt2=%v", gotAttempt1.seen, gotAttempt2.seen)
	}

	// Verify attempt 1 backoff preserved both task Logref and OutputLogref with readable content.
	if gotAttempt1.unixTimeEnd != 0 {
		t.Fatalf("expected attempt 1 backoff UnixTimeEndMs == 0, got %d", gotAttempt1.unixTimeEnd)
	}
	if !strings.HasPrefix(gotAttempt1.taskLogref, "t-") {
		t.Fatalf("expected attempt 1 backoff task Logref with t- prefix, got %q", gotAttempt1.taskLogref)
	}
	if gotAttempt1.taskLogErr != nil || !strings.Contains(gotAttempt1.taskLog, "task failed") {
		t.Fatalf("expected readable attempt 1 task log, got err=%v content=%q", gotAttempt1.taskLogErr, gotAttempt1.taskLog)
	}
	if !strings.HasPrefix(gotAttempt1.outputLogref, "c-") {
		t.Fatalf("expected attempt 1 backoff OutputLogref with c- prefix, got %q", gotAttempt1.outputLogref)
	}
	if gotAttempt1.outputLogErr != nil || !strings.Contains(gotAttempt1.outputLog, "transient init output attempt 1") {
		t.Fatalf("expected attempt 1 OutputLogref to contain non-JSON output, got err=%v content=%q", gotAttempt1.outputLogErr, gotAttempt1.outputLog)
	}
	if gotAttempt1.errorCode != 1 || !strings.Contains(gotAttempt1.errorMessage, "transient init output attempt 1") || gotAttempt1.repoURI != repoDir {
		t.Fatalf("expected structured error fields on attempt 1 backoff, got code=%d msg=%q uri=%q", gotAttempt1.errorCode, gotAttempt1.errorMessage, gotAttempt1.repoURI)
	}

	// Verify attempt 2 backoff got fresh logs and readable attempt 2 output.
	if gotAttempt2.unixTimeEnd != 0 {
		t.Fatalf("expected attempt 2 backoff UnixTimeEndMs == 0, got %d", gotAttempt2.unixTimeEnd)
	}
	if gotAttempt2.taskLogref == "" || gotAttempt2.taskLogref == gotAttempt1.taskLogref {
		t.Fatalf("expected fresh task Logref on attempt 2, got %q (attempt 1 was %q)", gotAttempt2.taskLogref, gotAttempt1.taskLogref)
	}
	if gotAttempt2.outputLogErr != nil || !strings.Contains(gotAttempt2.outputLog, "transient init output attempt 2") {
		t.Fatalf("expected readable attempt 2 OutputLogref, got err=%v content=%q", gotAttempt2.outputLogErr, gotAttempt2.outputLog)
	}
	if gotAttempt2.errorCode != 1 || !strings.Contains(gotAttempt2.errorMessage, "transient init output attempt 2") {
		t.Fatalf("expected structured error fields on attempt 2 backoff, got code=%d msg=%q", gotAttempt2.errorCode, gotAttempt2.errorMessage)
	}

	// After attempt 3 succeeds with clean restic JSON, superseded failed-attempt logs must have
	// been cleaned up, OutputLogref must be empty (raw JSON lives in Operation.Logref), and
	// structured OperationInitialize fields must reflect ACTION_INITIALIZED.
	for _, oldRef := range []string{gotAttempt1.taskLogref, gotAttempt1.outputLogref, gotAttempt2.taskLogref, gotAttempt2.outputLogref} {
		if _, err := ls.Open(oldRef); !errors.Is(err, logstore.ErrLogNotFound) {
			t.Fatalf("expected superseded log %q to be deleted, got err=%v", oldRef, err)
		}
	}
	finalInit := finalOp.GetOperationInitialize()
	if finalInit.GetAction() != v1.OperationInitialize_ACTION_INITIALIZED ||
		finalInit.GetRepositoryId() != wantGUID ||
		finalInit.GetRepositoryUri() != repoDir ||
		finalInit.GetErrorCode() != 0 ||
		finalInit.GetErrorMessage() != "" ||
		finalInit.GetOutputLogref() != "" {
		t.Fatalf("unexpected final OperationInitialize fields: %+v", finalInit)
	}
	if finalOp.DisplayMessage != "" {
		t.Fatalf("expected empty DisplayMessage on final success, got %q", finalOp.DisplayMessage)
	}
	remainingLogs, err := ls.FindLogsWithParent(finalOp.Id)
	if err != nil {
		t.Fatalf("ls.FindLogsWithParent(%d): %v", finalOp.Id, err)
	}
	wantLogs := []string{finalOp.Logref}
	if !slices.Equal(remainingLogs, wantLogs) {
		t.Fatalf("expected only final attempt task log %v owned by op %d, got %v", wantLogs, finalOp.Id, remainingLogs)
	}
	finalTaskLog, err := readLogStore(ls, finalOp.Logref)
	if err != nil || !strings.Contains(finalTaskLog, wantGUID) {
		t.Fatalf("expected final attempt task Logref to contain raw initialized JSON with GUID, got err=%v content=%q", err, finalTaskLog)
	}
}

func TestPendingInitializeJSONExitErrorPopulatesStructuredFieldsWithoutOutputLogref(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	fakeRestic := filepath.Join(dir, "restic")
	script := `#!/bin/sh
case "$1" in
  cat)
    exit 10
    ;;
  init)
    echo '{"message_type":"exit_error","code":1,"message":"Fatal: Fatal: create repository at /bad failed: permission denied"}' >&2
    exit 1
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "json-exit-err-inst",
		Repos: []*v1.Repo{
			{Id: "json-err-repo", Uri: repoDir, Password: "pw", AutoInitialize: true},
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

	var obsMu sync.Mutex
	var snap backoffSnapshot
	done := make(chan struct{})
	sub := opLog.Subscribe()
	subDone := make(chan struct{})
	go func() {
		defer close(subDone)
		for ev := range sub.Events() {
			obsMu.Lock()
			if !snap.seen {
				for _, op := range ev.Ops {
					if op.GetOperationInitialize() != nil &&
						op.Status == v1.OperationStatus_STATUS_PENDING &&
						strings.Contains(op.DisplayMessage, "waiting for retry (attempt 1)") {
						snap = captureBackoffSnapshot(op, ls)
						close(done)
						break
					}
				}
			}
			obsMu.Unlock()
		}
	}()
	t.Cleanup(func() {
		opLog.Unsubscribe(sub)
		<-subDone
	})

	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls, withTestInitBackoff(10*time.Second, time.Minute))
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	ctx := startTestOrchestrator(t, orch)

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for JSON exit_error backoff")
	}

	obsMu.Lock()
	got := snap
	obsMu.Unlock()

	if got.errorCode != 1 {
		t.Fatalf("expected ErrorCode=1, got %d", got.errorCode)
	}
	wantMsg := "create repository at /bad failed: permission denied"
	if got.errorMessage != wantMsg {
		t.Fatalf("expected ErrorMessage=%q, got %q", wantMsg, got.errorMessage)
	}
	if got.repoURI != repoDir {
		t.Fatalf("expected RepositoryUri=%q, got %q", repoDir, got.repoURI)
	}
	if got.outputLogref != "" {
		t.Fatalf("expected empty OutputLogref for pure JSON exit_error, got %q", got.outputLogref)
	}
	if strings.Contains(got.displayMessage, `"message_type"`) {
		t.Fatalf("expected DisplayMessage without raw JSON, got %q", got.displayMessage)
	}
	if got.taskLogErr != nil || !strings.Contains(got.taskLog, `"message_type":"exit_error"`) {
		t.Fatalf("expected raw exit_error JSON preserved in Operation.Logref, got err=%v content=%q", got.taskLogErr, got.taskLog)
	}
}

func TestSchedulePendingInitializeSupersedesDefaultAndIsEphemeralAcrossRestart(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("find restic binary: %v", err)
	}
	flags := []string{"--no-cache", "--insecure-no-password"}

	t.Run("supersedes default discovery-only task with allowInit=true", func(t *testing.T) {
		t.Parallel()

		repoDir := t.TempDir()
		cfg := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "ephemeral-inst",
			Repos: []*v1.Repo{
				{Id: "ui-pending", Uri: repoDir, Flags: flags, AutoInitialize: false},
			},
			Plans: []*v1.Plan{
				{
					Id:       "plan1",
					Repo:     "ui-pending",
					Paths:    []string{t.TempDir()},
					Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}},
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

		orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, ls, withTestInitBackoff(100*time.Millisecond, 500*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		ctx := startTestOrchestrator(t, orch)

		// Default task (allowInit=false) must NOT initialize repoDir.
		testutil.Try(t, ctx, func() error {
			var sawDisabled bool
			if err := opLog.Query(oplog.Query{}.SetRepoID("ui-pending"), func(op *v1.Operation) error {
				if op.GetOperationInitialize() != nil && strings.Contains(op.DisplayMessage, "auto-initialize disabled") {
					sawDisabled = true
				}
				return nil
			}); err != nil {
				return err
			}
			if !sawDisabled {
				return errors.New("waiting for discovery-only attempt")
			}
			return nil
		})

		// SchedulePendingInitialize supersedes default task with ephemeral allowInit=true.
		if err := orch.SchedulePendingInitialize(cfg.Repos[0]); err != nil {
			t.Fatalf("SchedulePendingInitialize: %v", err)
		}

		testutil.Try(t, ctx, func() error {
			r := config.FindRepo(orch.Config(), "ui-pending")
			if r == nil || r.Guid == "" {
				return errors.New("waiting for ui-pending initialization via ephemeral task")
			}
			if config.FindPlan(orch.Config(), "plan1") == nil {
				return errors.New("waiting for plan1 activation")
			}
			return nil
		})

		persisted, err := cfgMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		saved := config.FindRepo(persisted, "ui-pending")
		if saved == nil || saved.Guid == "" || saved.AutoInitialize {
			t.Fatalf("expected persisted Guid with AutoInitialize=false untouched, got %+v", saved)
		}
	})

	t.Run("ephemeral task survives unrelated config edit but falls back to discovery-only on restart", func(t *testing.T) {
		t.Parallel()

		emptyDir := t.TempDir()
		activeRepo := makeTestRepo(t, "active1")
		cfg := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "restart-inst",
			Repos: []*v1.Repo{
				activeRepo,
				{Id: "ui-pending", Uri: emptyDir, Flags: flags, AutoInitialize: false},
			},
		}
		cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}

		orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, nil, withTestInitBackoff(50*time.Millisecond, 200*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}

		initialInits := queuedInitTasks(orch, "ui-pending")
		if len(initialInits) != 1 || !initialInits[0].isManaged() {
			t.Fatalf("expected 1 initial managed default init task, got %d", len(initialInits))
		}
		initialOpID := initialInits[0].Op.GetId()

		// Queue ephemeral allowInit=true without running orch.Run().
		if err := orch.SchedulePendingInitialize(cfg.Repos[1]); err != nil {
			t.Fatalf("SchedulePendingInitialize: %v", err)
		}
		inits := queuedInitTasks(orch, "ui-pending")
		if len(inits) != 1 || !inits[0].isManaged() || inits[0].Op.GetId() == initialOpID {
			t.Fatalf("expected 1 replacement managed ephemeral init task (op != %d), got %d", initialOpID, len(inits))
		}
		ephemeralOpID := inits[0].Op.GetId()

		// Unrelated config change (adding active2) + clock jump must preserve the ephemeral task
		// without adding a duplicate default task.
		if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			c.Repos = append(c.Repos, makeTestRepo(t, "active2"))
			c.Modno++
			return c, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := orch.RefreshConfig(); err != nil {
			t.Fatalf("RefreshConfig: %v", err)
		}
		if err := orch.rescheduleOnClockJump(); err != nil {
			t.Fatalf("rescheduleOnClockJump: %v", err)
		}
		initsAfter := queuedInitTasks(orch, "ui-pending")
		if len(initsAfter) != 1 || !initsAfter[0].isManaged() || initsAfter[0].Op.GetId() != ephemeralOpID {
			t.Fatalf("expected exact same ephemeral init task preserved across unrelated edits, got %d tasks", len(initsAfter))
		}

		// Simulate restart: new Orchestrator with the same configMgr (AutoInitialize=false).
		// It must fall back to discovery-only (allowInit=false) and NOT initialize emptyDir.
		restartedOpLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		restarted, err := NewOrchestrator(resticBin, cfgMgr, restartedOpLog, nil, withTestInitBackoff(50*time.Millisecond, 200*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		restartedInits := queuedInitTasks(restarted, "ui-pending")
		if len(restartedInits) != 1 || !restartedInits[0].isManaged() {
			t.Fatalf("expected 1 managed discovery-only init task after restart, got %d", len(restartedInits))
		}

		ctx := startTestOrchestrator(t, restarted)
		testutil.Try(t, ctx, func() error {
			var sawDisabled bool
			if err := restartedOpLog.Query(oplog.Query{}.SetRepoID("ui-pending"), func(op *v1.Operation) error {
				if op.GetOperationInitialize() != nil && strings.Contains(op.DisplayMessage, "auto-initialize disabled") {
					sawDisabled = true
				}
				return nil
			}); err != nil {
				return err
			}
			if !sawDisabled {
				return errors.New("waiting for discovery-only probe on restart")
			}
			return nil
		})

		r := restic.NewRepo(resticBin, emptyDir, restic.WithFlags(flags...))
		if err := r.Exists(context.Background()); !errors.Is(err, restic.ErrRepoNotFound) {
			t.Fatalf("expected emptyDir to remain uninitialized after restart, got %v", err)
		}
	})
}

func TestActiveInitTrackingPreventsDuplicatesAcrossQueueResetsAndConfigEdits(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	const wantGUID = "fedcba0987654321fedcba0987654321fedcba0987654321fedcba0987654321"
	dir := t.TempDir()
	entered1 := filepath.Join(dir, "entered1")
	release1 := filepath.Join(dir, "release1")
	entered2 := filepath.Join(dir, "entered2")
	release2 := filepath.Join(dir, "release2")
	badURI := filepath.Join(dir, "bad-uri")
	goodURI := filepath.Join(dir, "good-uri")
	fakeRestic := filepath.Join(dir, "restic")

	// Script checks RESTIC_REPOSITORY:
	// - When pointed at badURI: first call signals entered1 and waits for release1, then exits 1 (transient error).
	//   Second call signals entered2 and waits for release2, then exits 1.
	// - When pointed at goodURI: immediately succeeds with wantGUID.
	script := `#!/bin/sh
if [ "$1" = "snapshots" ]; then
  echo "[]"
  exit 0
fi
if [ "$RESTIC_REPOSITORY" = "` + goodURI + `" ]; then
  echo '{"id":"` + wantGUID + `","version":2}'
  exit 0
fi
if [ ! -f "` + entered1 + `" ]; then
  touch "` + entered1 + `"
  while [ ! -f "` + release1 + `" ]; do sleep 0.02; done
  echo "offline attempt 1" >&2
  exit 1
fi
if [ ! -f "` + entered2 + `" ]; then
  touch "` + entered2 + `"
  while [ ! -f "` + release2 + `" ]; do sleep 0.02; done
  echo "offline attempt 2" >&2
  exit 1
fi
echo "unexpected third bad-uri attempt" >&2
exit 1
`
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inflight-inst",
		Repos: []*v1.Repo{
			makeTestRepo(t, "other-active"),
			{Id: "pending-repo", Uri: badURI, Password: "pw", AutoInitialize: false},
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

	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls, withTestInitBackoff(50*time.Millisecond, 200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	initialInits := queuedInitTasks(orch, "pending-repo")
	if len(initialInits) != 1 {
		t.Fatalf("expected 1 initial init task, got %d", len(initialInits))
	}
	firstOpID := initialInits[0].Op.GetId()

	ctx := startTestOrchestrator(t, orch)

	// Wait until attempt 1 is actively in-flight.
	testutil.Try(t, ctx, func() error {
		if _, err := os.Stat(entered1); err != nil {
			return errors.New("waiting for attempt 1 in-flight")
		}
		return nil
	})

	// Trigger clock jump and unrelated config edit while attempt 1 is in-flight.
	if err := orch.rescheduleOnClockJump(); err != nil {
		t.Fatalf("rescheduleOnClockJump: %v", err)
	}
	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos = append(c.Repos, makeTestRepo(t, "other-active-2"))
		c.Modno++
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig: %v", err)
	}

	// Must NOT have queued a duplicate InitializeTask while attempt 1 is running.
	if got := len(queuedInitTasks(orch, "pending-repo")); got != 0 {
		t.Fatalf("expected 0 queued init tasks while attempt 1 is in-flight, got %d", got)
	}

	// Release attempt 1 -> should retry in-place with the SAME op ID and enter attempt 2.
	if err := os.WriteFile(release1, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.Try(t, ctx, func() error {
		if _, err := os.Stat(entered2); err != nil {
			return errors.New("waiting for attempt 2 in-flight")
		}
		return nil
	})

	// Confirm same op ID was reused for attempt 2.
	var initIDs []int64
	if err := opLog.Query(oplog.Query{}.SetRepoID("pending-repo"), func(op *v1.Operation) error {
		if op.GetOperationInitialize() != nil {
			initIDs = append(initIDs, op.Id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(initIDs) != 1 || initIDs[0] != firstOpID {
		t.Fatalf("expected single reused op %d across in-flight reset + retry, got %v", firstOpID, initIDs)
	}

	// While attempt 2 is in-flight against badURI, edit pending-repo to goodURI!
	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		for _, r := range c.Repos {
			if r.Id == "pending-repo" {
				r.Uri = goodURI
			}
		}
		c.Modno++
		return c, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig after URI edit: %v", err)
	}

	// Still must not queue a duplicate while attempt 2 is in-flight.
	if got := len(queuedInitTasks(orch, "pending-repo")); got != 0 {
		t.Fatalf("expected 0 queued init tasks while attempt 2 is in-flight, got %d", got)
	}

	// Release attempt 2 (fails on stale badURI) -> must NOT retry stale badURI,
	// and must immediately schedule a fresh InitializeTask for goodURI that succeeds!
	if err := os.WriteFile(release2, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.Try(t, ctx, func() error {
		r := config.FindRepo(orch.Config(), "pending-repo")
		if r == nil || r.Guid != wantGUID {
			return errors.New("waiting for pending-repo to activate on updated goodURI")
		}
		return nil
	})

	// Verify the superseded firstOpID was finalized out of STATUS_PENDING (no zombie pending op).
	firstOp, err := opLog.Get(firstOpID)
	if err != nil {
		t.Fatalf("opLog.Get(firstOpID): %v", err)
	}
	if firstOp.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("expected stale firstOpID finalized to STATUS_SYSTEM_CANCELLED, got %v", firstOp.Status)
	}
	if firstOp.UnixTimeEndMs == 0 {
		t.Fatalf("expected non-zero UnixTimeEndMs on finalized firstOpID")
	}
}

func TestStaleInitTaskCancelledWhenURIChangedOrDeletedMidProbe(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	const wrongGUID = "1111111111111111111111111111111111111111111111111111111111111111"
	const goodGUID = "2222222222222222222222222222222222222222222222222222222222222222"

	t.Run("URI changed mid-probe cancels stale op without committing wrong GUID", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		enteredWrong := filepath.Join(dir, "entered_wrong")
		releaseWrong := filepath.Join(dir, "release_wrong")
		wrongURI := filepath.Join(dir, "wrong-existing")
		goodURI := filepath.Join(dir, "good-existing")
		fakeRestic := filepath.Join(dir, "restic")

		script := `#!/bin/sh
if [ "$1" = "snapshots" ]; then
  echo "[]"
  exit 0
fi
if [ "$RESTIC_REPOSITORY" = "` + wrongURI + `" ]; then
  touch "` + enteredWrong + `"
  while [ ! -f "` + releaseWrong + `" ]; do sleep 0.02; done
  echo '{"id":"` + wrongGUID + `","version":2}'
  exit 0
fi
if [ "$RESTIC_REPOSITORY" = "` + goodURI + `" ]; then
  echo '{"id":"` + goodGUID + `","version":2}'
  exit 0
fi
exit 1
`
		if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		cfg := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "midprobe-uri-inst",
			Repos: []*v1.Repo{
				{Id: "r1", Uri: wrongURI, Password: "pw", AutoInitialize: false},
			},
		}
		cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, nil, withTestInitBackoff(50*time.Millisecond, 200*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		initialInits := queuedInitTasks(orch, "r1")
		if len(initialInits) != 1 {
			t.Fatalf("expected 1 initial init task, got %d", len(initialInits))
		}
		staleOpID := initialInits[0].Op.GetId()

		ctx := startTestOrchestrator(t, orch)

		// Wait until probe against wrongURI is in-flight.
		testutil.Try(t, ctx, func() error {
			if _, err := os.Stat(enteredWrong); err != nil {
				return errors.New("waiting for probe on wrongURI")
			}
			return nil
		})

		// Change URI mid-probe to goodURI.
		if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			c.Repos[0].Uri = goodURI
			c.Modno++
			return c, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := orch.RefreshConfig(); err != nil {
			t.Fatal(err)
		}

		// Release wrongURI probe so it succeeds with wrongGUID.
		if err := os.WriteFile(releaseWrong, []byte("go"), 0o644); err != nil {
			t.Fatal(err)
		}

		// r1 must activate with goodGUID (not wrongGUID).
		testutil.Try(t, ctx, func() error {
			r := config.FindRepo(orch.Config(), "r1")
			if r == nil || r.Guid == "" {
				return errors.New("waiting for r1 activation")
			}
			if r.Guid != goodGUID {
				t.Fatalf("r1 committed wrong GUID %q, want %q", r.Guid, goodGUID)
			}
			return nil
		})

		// Stale op must be STATUS_SYSTEM_CANCELLED and no op may have wrongGUID.
		staleOp, err := opLog.Get(staleOpID)
		if err != nil {
			t.Fatalf("opLog.Get(staleOpID): %v", err)
		}
		if staleOp.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			t.Fatalf("expected stale init op to be STATUS_SYSTEM_CANCELLED, got %v (guid=%q)", staleOp.Status, staleOp.RepoGuid)
		}
		if err := opLog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.RepoGuid == wrongGUID {
				t.Fatalf("found op %d polluted with uncommitted wrongGUID %q (status=%v)", op.Id, op.RepoGuid, op.Status)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("repo deleted mid-probe cancels stale op with empty GUID", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		entered := filepath.Join(dir, "entered")
		release := filepath.Join(dir, "release")
		repoURI := filepath.Join(dir, "deleted-existing")
		fakeRestic := filepath.Join(dir, "restic")

		script := `#!/bin/sh
touch "` + entered + `"
while [ ! -f "` + release + `" ]; do sleep 0.02; done
echo '{"id":"` + wrongGUID + `","version":2}'
exit 0
`
		if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		cfg := &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: "midprobe-delete-inst",
			Repos: []*v1.Repo{
				{Id: "r1", Uri: repoURI, Password: "pw", AutoInitialize: false},
			},
		}
		cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
		opLog, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}
		orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, nil, withTestInitBackoff(50*time.Millisecond, 200*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		initialInits := queuedInitTasks(orch, "r1")
		if len(initialInits) != 1 {
			t.Fatalf("expected 1 initial init task, got %d", len(initialInits))
		}
		staleOpID := initialInits[0].Op.GetId()

		ctx := startTestOrchestrator(t, orch)

		testutil.Try(t, ctx, func() error {
			if _, err := os.Stat(entered); err != nil {
				return errors.New("waiting for probe to start")
			}
			return nil
		})

		// Delete r1 mid-probe.
		if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
			c.Repos = nil
			c.Modno++
			return c, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := orch.RefreshConfig(); err != nil {
			t.Fatal(err)
		}

		// Release probe so it returns wrongGUID.
		if err := os.WriteFile(release, []byte("go"), 0o644); err != nil {
			t.Fatal(err)
		}

		testutil.Try(t, ctx, func() error {
			op, err := opLog.Get(staleOpID)
			if err != nil {
				return err
			}
			if op.Status == v1.OperationStatus_STATUS_INPROGRESS || op.Status == v1.OperationStatus_STATUS_PENDING {
				return errors.New("waiting for stale op to finish")
			}
			if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
				t.Fatalf("expected deleted-repo init op to be STATUS_SYSTEM_CANCELLED, got %v", op.Status)
			}
			if op.RepoGuid != "" {
				t.Fatalf("expected empty RepoGuid on cancelled deleted-repo init op, got %q", op.RepoGuid)
			}
			return nil
		})

		if got := len(queuedInitTasks(orch, "r1")); got != 0 {
			t.Fatalf("expected no init task rescheduled for deleted repo, got %d", got)
		}
	})
}

func TestSchedulePendingInitializeSupersedesInFlightTask(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	const wantGUID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dir := t.TempDir()
	inFlightMarker := filepath.Join(dir, "in_flight")
	initedMarker := filepath.Join(dir, "inited")
	fakeRestic := filepath.Join(dir, "restic")

	// First `cat` call blocks (simulating slow probe on default allowInit=false task) until cancelled.
	// Subsequent `cat` exits 10 (ErrRepoNotFound) until `init` runs; `init` succeeds; then `cat` returns wantGUID.
	script := `#!/bin/sh
case "$1" in
  cat)
    if [ -f "` + initedMarker + `" ]; then
      echo '{"id":"` + wantGUID + `","version":2}'
      exit 0
    fi
    if [ ! -f "` + inFlightMarker + `" ]; then
      touch "` + inFlightMarker + `"
      sleep 30
      exit 1
    fi
    exit 10
    ;;
  init)
    touch "` + initedMarker + `"
    echo "initialized"
    exit 0
    ;;
  snapshots)
    echo "[]"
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

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "supersede-inflight",
		Repos: []*v1.Repo{
			{Id: "repo1", Uri: t.TempDir(), Password: "pw", AutoInitialize: false},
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

	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls, withTestInitBackoff(50*time.Millisecond, 200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	initialInits := queuedInitTasks(orch, "repo1")
	if len(initialInits) != 1 {
		t.Fatalf("expected 1 initial init task, got %d", len(initialInits))
	}
	supersededOpID := initialInits[0].Op.GetId()

	ctx := startTestOrchestrator(t, orch)

	// Wait for default discovery-only task to be in-flight.
	testutil.Try(t, ctx, func() error {
		if _, err := os.Stat(inFlightMarker); err != nil {
			return errors.New("waiting for default task to enter restic")
		}
		return nil
	})

	// Supersede the in-flight default task with ephemeral allowInit=true.
	// It should cancel the hanging default probe immediately and initialize the repo.
	if err := orch.SchedulePendingInitialize(cfg.Repos[0]); err != nil {
		t.Fatalf("SchedulePendingInitialize: %v", err)
	}

	testutil.Try(t, ctx, func() error {
		r := config.FindRepo(orch.Config(), "repo1")
		if r == nil || r.Guid != wantGUID {
			return errors.New("waiting for ephemeral allowInit=true task to initialize repo1")
		}
		return nil
	})

	supersededOp, err := opLog.Get(supersededOpID)
	if err != nil {
		t.Fatalf("opLog.Get(supersededOpID): %v", err)
	}
	if supersededOp.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("expected superseded op status STATUS_SYSTEM_CANCELLED, got %v", supersededOp.Status)
	}
	if strings.Contains(supersededOp.DisplayMessage, "cancelled by user request") {
		t.Fatalf("expected system-cancelled op message not to claim user request, got %q", supersededOp.DisplayMessage)
	}
	if !strings.Contains(supersededOp.DisplayMessage, "cancelled by system") {
		t.Fatalf("expected system-cancelled op message to note system cancellation, got %q", supersededOp.DisplayMessage)
	}
}

func TestSyncMetricSeriesRetainsPendingRepoAndPeerPendingRepoSkipsInit(t *testing.T) {
	// Not t.Parallel() because metric.GetRegistry() is process-global.
	activeRepo := makeTestRepo(t, "metric-active-repo")
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "metric-inst",
		Repos: []*v1.Repo{
			activeRepo,
			{Id: "metric-pending-local", Uri: t.TempDir(), Password: "pw", AutoInitialize: false},
			{Id: "metric-pending-peer", Uri: "http://peer", OriginInstanceId: "remote-inst", Guid: ""},
		},
	}
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	orch, err := NewOrchestrator("", cfgMgr, opLog, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Peer repo with empty GUID must NEVER schedule an InitializeTask.
	if got := len(queuedInitTasks(orch, "metric-pending-local")); got != 1 {
		t.Fatalf("expected 1 queued init task for metric-pending-local, got %d", got)
	}
	if got := len(queuedInitTasks(orch, "metric-pending-peer")); got != 0 {
		t.Fatalf("expected 0 queued init tasks for peer repo metric-pending-peer, got %d", got)
	}

	scrapeMetrics := func() string {
		rec := httptest.NewRecorder()
		metric.GetRegistry().Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}

	const pendingSuccessSeries = `backrest_tasks_run_total{plan_id="_system_",repo_id="metric-pending-local",status="success",task_type="initialize"}`
	if body := scrapeMetrics(); !strings.Contains(body, pendingSuccessSeries) {
		t.Fatalf("expected initialize metric series for metric-pending-local, got:\n%s", body)
	}
	if body := scrapeMetrics(); strings.Contains(body, `repo_id="metric-pending-peer"`) {
		t.Fatalf("did not expect metric series for peer pending repo, got:\n%s", body)
	}

	// Record a retrying initialize run and verify an unrelated config edit retains both
	// the pre-registered and recorded initialize series for metric-pending-local.
	metric.GetRegistry().RecordTaskRun("metric-pending-local", tasks.PlanForSystemTasks, tasks.TaskTypeInitialize, 0.1, metric.TaskStatusRetrying)
	const pendingRetryingSeries = `backrest_tasks_run_total{plan_id="_system_",repo_id="metric-pending-local",status="retrying",task_type="initialize"} 1`

	updated := proto.Clone(cfg).(*v1.Config)
	updated.Plans = []*v1.Plan{makeTestPlan("metric-plan", activeRepo.Id)}
	updated.Modno++
	if err := orch.applyConfig(updated); err != nil {
		t.Fatal(err)
	}
	if body := scrapeMetrics(); !strings.Contains(body, pendingSuccessSeries) || !strings.Contains(body, pendingRetryingSeries) {
		t.Fatalf("expected pending initialize metric series retained across unrelated config edit, got:\n%s", body)
	}

	// Removing metric-pending-local drops its series.
	removed := proto.Clone(updated).(*v1.Config)
	removed.Repos = []*v1.Repo{activeRepo}
	removed.Modno++
	if err := orch.applyConfig(removed); err != nil {
		t.Fatal(err)
	}
	if body := scrapeMetrics(); strings.Contains(body, `repo_id="metric-pending-local"`) {
		t.Fatalf("expected removed pending repo metric series to be deleted")
	}
}

func TestCancelPendingInitializeOperation(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	dir := t.TempDir()
	fakeRestic := filepath.Join(dir, "restic")
	// Fails quickly so the task enters retry backoff.
	if err := os.WriteFile(fakeRestic, []byte("#!/bin/sh\necho 'offline' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "cancel-init-inst",
		Repos: []*v1.Repo{
			{Id: "cancel-repo", Uri: t.TempDir(), Password: "pw", AutoInitialize: false},
		},
	}
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	// Use a long backoff so after attempt 1 it is reliably sitting queued in backoff.
	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, nil, withTestInitBackoff(10*time.Second, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	ctx := startTestOrchestrator(t, orch)

	var opID int64
	testutil.Try(t, ctx, func() error {
		orch.mu.Lock()
		defer orch.mu.Unlock()
		inits := queuedInitTasks(orch, "cancel-repo")
		if len(inits) == 1 && inits[0].retryCount >= 1 {
			opID = inits[0].Op.GetId()
			return nil
		}
		return errors.New("waiting for first retry backoff")
	})

	if err := orch.CancelOperation(opID, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}
	op, err := opLog.Get(opID)
	if err != nil {
		t.Fatalf("opLog.Get: %v", err)
	}
	if op.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Fatalf("expected STATUS_USER_CANCELLED, got %v", op.Status)
	}
	if got := len(queuedInitTasks(orch, "cancel-repo")); got != 0 {
		t.Fatalf("expected cancelled pending init task not to respawn, got %d queued", got)
	}
}

func TestPendingInitializeRetryClearsStaleOutputLogrefWhenLaterAttemptFailsInExists(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	dir := t.TempDir()
	initCountFile := filepath.Join(dir, "init_count")
	fakeRestic := filepath.Join(dir, "restic")

	// Attempt 1: before init has run, `cat` returns exit 10 (ErrRepoNotFound) -> `init` runs,
	// writes output, records initCountFile, and fails.
	// Attempt 2+: once initCountFile exists, `cat` returns exit 1 (transient backend error) ->
	// fails inside Exists without running `init`.
	script := `#!/bin/sh
cmd="$1"
case "$cmd" in
  cat)
    if [ ! -f "` + initCountFile + `" ]; then
      echo "Fatal: unable to open config file: stat /config: no such file or directory" >&2
      exit 10
    fi
    echo "backend offline during exists probe" >&2
    exit 1
    ;;
  init)
    n=0
    if [ -f "` + initCountFile + `" ]; then
      n=$(cat "` + initCountFile + `")
    fi
    n=$((n + 1))
    echo "$n" > "` + initCountFile + `"
    echo "attempt 1 init output"
    echo "attempt 1 init failure" >&2
    exit 1
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "stale-output-inst",
		Repos: []*v1.Repo{
			{Id: "flaky-exists-repo", Uri: t.TempDir(), Password: "pw", AutoInitialize: true},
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

	var obsMu sync.Mutex
	var attempt1, attempt2 backoffSnapshot
	attempt2Done := make(chan struct{})

	sub := opLog.Subscribe()
	subDone := make(chan struct{})
	go func() {
		defer close(subDone)
		for ev := range sub.Events() {
			obsMu.Lock()
			for _, op := range ev.Ops {
				if op.GetOperationInitialize() == nil || op.Status != v1.OperationStatus_STATUS_PENDING {
					continue
				}
				if !attempt1.seen && strings.Contains(op.DisplayMessage, "waiting for retry (attempt 1)") {
					attempt1 = captureBackoffSnapshot(op, ls)
				}
				if !attempt2.seen && strings.Contains(op.DisplayMessage, "waiting for retry (attempt 2)") {
					attempt2 = captureBackoffSnapshot(op, ls)
					close(attempt2Done)
				}
			}
			obsMu.Unlock()
		}
	}()
	t.Cleanup(func() {
		opLog.Unsubscribe(sub)
		<-subDone
	})

	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, ls, withTestInitBackoff(40*time.Millisecond, 10*time.Second))
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	ctx := startTestOrchestrator(t, orch)

	select {
	case <-attempt2Done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for attempt 2 backoff")
	}

	obsMu.Lock()
	got1 := attempt1
	got2 := attempt2
	obsMu.Unlock()

	if !strings.HasPrefix(got1.outputLogref, "c-") || got1.outputLogErr != nil || !strings.Contains(got1.outputLog, "attempt 1 init output") {
		t.Fatalf("expected attempt 1 OutputLogref with init output, got ref=%q err=%v content=%q", got1.outputLogref, got1.outputLogErr, got1.outputLog)
	}
	if !strings.HasPrefix(got1.taskLogref, "t-") || got1.taskLogErr != nil {
		t.Fatalf("expected attempt 1 readable task Logref, got ref=%q err=%v", got1.taskLogref, got1.taskLogErr)
	}

	if got2.opID != got1.opID {
		t.Fatalf("expected same op ID reused across retries, got attempt1=%d attempt2=%d", got1.opID, got2.opID)
	}
	if got2.status != v1.OperationStatus_STATUS_PENDING || got2.unixTimeEnd != 0 {
		t.Fatalf("expected attempt 2 backoff STATUS_PENDING with UnixTimeEndMs=0, got status=%v end=%d", got2.status, got2.unixTimeEnd)
	}
	if got2.outputLogref != "" {
		t.Fatalf("expected empty OutputLogref when attempt 2 fails in Exists without Init, got stale %q", got2.outputLogref)
	}
	if !strings.HasPrefix(got2.taskLogref, "t-") || got2.taskLogref == got1.taskLogref {
		t.Fatalf("expected fresh task Logref on attempt 2, got %q (attempt 1 was %q)", got2.taskLogref, got1.taskLogref)
	}
	if got2.taskLogErr != nil || !strings.Contains(got2.taskLog, "backend offline during exists probe") {
		t.Fatalf("expected readable attempt 2 task log, got err=%v content=%q", got2.taskLogErr, got2.taskLog)
	}
	if !strings.Contains(got2.displayMessage, "backend offline during exists probe") {
		t.Fatalf("expected attempt 2 error in DisplayMessage, got %q", got2.displayMessage)
	}
	if got2.ownedLogsErr != nil || !slices.Equal(got2.ownedLogs, []string{got2.taskLogref}) {
		t.Fatalf("expected only attempt 2 task log [%q] in logStore, got %v (err=%v)", got2.taskLogref, got2.ownedLogs, got2.ownedLogsErr)
	}
	if _, err := ls.Open(got1.outputLogref); !errors.Is(err, logstore.ErrLogNotFound) {
		t.Fatalf("expected stale attempt 1 OutputLogref %q deleted from logStore, got err=%v", got1.outputLogref, err)
	}

	rawInitCount, err := os.ReadFile(initCountFile)
	if err != nil {
		t.Fatalf("read initCountFile: %v", err)
	}
	if got := strings.TrimSpace(string(rawInitCount)); got != "1" {
		t.Fatalf("expected restic init to run once (attempt 1 only), got %q", got)
	}
}

func TestSchedulePendingInitializeValidation(t *testing.T) {
	t.Parallel()

	activeRepo := makeTestRepo(t, "active")
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "val-inst",
		Repos:    []*v1.Repo{activeRepo},
	}
	orch, _, _ := newTestOrchestratorWithOpLog(t, cfg)

	if err := orch.SchedulePendingInitialize(nil); err == nil {
		t.Fatal("expected error for nil repo")
	}
	if err := orch.SchedulePendingInitialize(&v1.Repo{Id: "active", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)}); err == nil {
		t.Fatal("expected error for repo with non-empty guid")
	}
	if err := orch.SchedulePendingInitialize(&v1.Repo{Id: "peer", OriginInstanceId: "peer-1"}); err == nil {
		t.Fatal("expected error for remote repo")
	}
}

func TestLegacyPlaceholderGUIDAutoUpgradesOnStartup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	const wantGUID = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	dir := t.TempDir()
	fakeRestic := filepath.Join(dir, "restic")
	script := `#!/bin/sh
cmd="$1"
case "$cmd" in
  cat)
    echo '{"id":"` + wantGUID + `","version":2}'
    exit 0
    ;;
  init)
    echo "init must never be called for legacy placeholder repo" >&2
    exit 99
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256([]byte("legacy-repo"))
	placeholderGUID := hex.EncodeToString(sum[:])

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "legacy-upgrade-inst",
		Repos: []*v1.Repo{
			{Id: "legacy-repo", Guid: placeholderGUID, Uri: t.TempDir(), Password: "pw", AutoInitialize: true},
		},
	}
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	backupOp := &v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          "legacy-repo",
		RepoGuid:        placeholderGUID,
		PlanId:          "legacy-plan",
		FlowId:          1,
		UnixTimeStartMs: 1_000,
		UnixTimeEndMs:   2_000,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if err := opLog.Add(backupOp); err != nil {
		t.Fatalf("opLog.Add(backupOp): %v", err)
	}

	orch, err := NewOrchestrator(fakeRestic, cfgMgr, opLog, nil, withTestInitBackoff(40*time.Millisecond, 200*time.Millisecond))
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}
	ctx := startTestOrchestrator(t, orch)

	testutil.Try(t, ctx, func() error {
		r := config.FindRepo(orch.Config(), "legacy-repo")
		if r == nil || r.Guid != wantGUID {
			return errors.New("waiting for legacy-repo GUID upgrade")
		}
		gotBackup, err := opLog.Get(backupOp.Id)
		if err != nil {
			return err
		}
		if gotBackup.RepoGuid != wantGUID {
			return errors.New("waiting for historical backup op GUID migration")
		}
		var foundInit bool
		if err := opLog.Query(oplog.Query{}.SetRepoGUID(wantGUID), func(op *v1.Operation) error {
			initOp := op.GetOperationInitialize()
			if initOp != nil &&
				op.Status == v1.OperationStatus_STATUS_SUCCESS &&
				initOp.Action == v1.OperationInitialize_ACTION_CONNECTED_EXISTING &&
				initOp.RepositoryId == wantGUID {
				foundInit = true
			}
			return nil
		}); err != nil {
			return err
		}
		if !foundInit {
			return errors.New("waiting for completed ACTION_CONNECTED_EXISTING OperationInitialize")
		}
		if got := len(queuedInitTasks(orch, "legacy-repo")); got != 0 {
			return errors.New("waiting for InitializeTask removal after upgrade")
		}
		return nil
	})
}
