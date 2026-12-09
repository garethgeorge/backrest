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
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForgetSnapshotRunTaskDeletesOpWithoutError(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	fakeRestic := filepath.Join(t.TempDir(), "restic")
	script := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(fakeRestic, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	repo1 := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos:    []*v1.Repo{repo1},
	}
	orch, opLog, _ := newTestOrch(t, cfg, "")
	orch.engines.Register(repo.EngineRestic, repo.EngineConfig{BinPath: fakeRestic})

	st, err := orch.NewRun(tasks.NewOneoffForgetSnapshotTask(repo1, "plan1", 1, time.Now(), "deadbeef"), time.Now())
	if err != nil {
		t.Fatalf("NewRun: %v", err)
	}
	if err := orch.RunTask(context.Background(), st); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if _, err := opLog.Get(st.Op.Id); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("expected forget_snapshot op %d to be deleted from oplog, got err=%v", st.Op.Id, err)
	}
}

type recordedHookPing struct {
	Path string
	Body string
}

func newHookCaptureServer(t *testing.T) (*httptest.Server, *[]recordedHookPing, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var pings []recordedHookPing
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		pings = append(pings, recordedHookPing{
			Path: r.URL.Path,
			Body: string(body),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &pings, &mu
}

func snapshotPings(pings *[]recordedHookPing, mu *sync.Mutex) []recordedHookPing {
	mu.Lock()
	defer mu.Unlock()
	out := make([]recordedHookPing, len(*pings))
	copy(out, *pings)
	return out
}

func resetPings(pings *[]recordedHookPing, mu *sync.Mutex) {
	mu.Lock()
	defer mu.Unlock()
	*pings = nil
}

func countByPath(pings []recordedHookPing, p string) int {
	n := 0
	for _, ping := range pings {
		if ping.Path == p {
			n++
		}
	}
	return n
}

func TestRunTaskInaccessibleRepoErrorHooks(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	require.NoError(t, err)

	srv, pings, mu := newHookCaptureServer(t)

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	missingRepoDir := filepath.Join(t.TempDir(), "does-not-exist")
	sourceDir := t.TempDir()

	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:         "missing-repo",
				Guid:       repoGUID,
				Uri:        missingRepoDir,
				Password:   "test",
				AutoUnlock: true,
				Flags:      []string{"--no-cache"},
				ForgetPolicy: &v1.ForgetPolicy{
					Retention: &v1.RetentionPolicy{
						Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/repo-any-error",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/repo-check-error",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_PRUNE_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/repo-prune-error",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_FORGET_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/repo-forget-error",
							},
						},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "plan1",
				Repo:  "missing-repo",
				Paths: []string{sourceDir},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/plan-combined",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_ANY_ERROR,
							v1.Hook_CONDITION_SNAPSHOT_ERROR,
							v1.Hook_CONDITION_SNAPSHOT_END,
						},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/plan-multi",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/plan-end",
							},
						},
					},
				},
			},
		},
	}

	orch, opLog, _ := newTestOrch(t, cfg, resticBin)
	repoProto := cfg.Repos[0]
	planProto := cfg.Plans[0]

	runTask := func(task tasks.Task) (*v1.Operation, error) {
		st, err := orch.NewRun(task, time.Now())
		require.NoError(t, err)
		err = orch.RunTask(context.Background(), st)
		return st.Op, err
	}

	t.Run("scheduled backup fails on auto unlock and triggers both repo and plan hooks", func(t *testing.T) {
		resetPings(pings, mu)
		op, err := runTask(tasks.NewOneoffBackupTask(repoProto, planProto, time.Now(), false))
		require.Error(t, err)
		require.NotNil(t, op)

		storedOp, err := opLog.Get(op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)
		assert.Contains(t, storedOp.DisplayMessage, "auto unlock repo")

		got := snapshotPings(pings, mu)
		// Plan start hook ran (/start), multi-condition hook matched error once (/fail, not /log),
		// standalone end hook ran (/log) with error body, and repo ANY_ERROR hook ran (/fail).
		assert.Equal(t, 1, countByPath(got, "/plan-combined/start"))
		assert.Equal(t, 1, countByPath(got, "/plan-multi/fail"))
		assert.Equal(t, 0, countByPath(got, "/plan-multi/log"))
		assert.Equal(t, 1, countByPath(got, "/plan-end/log"))
		assert.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))

		for _, ping := range got {
			if strings.HasSuffix(ping.Path, "/fail") || ping.Path == "/plan-end/log" {
				assert.Contains(t, ping.Body, "Task: "+tasks.NewOneoffBackupTask(repoProto, planProto, time.Now(), false).Name())
				assert.Contains(t, ping.Body, "Error: auto unlock repo")
			}
		}

		// Verify child RunHook operations were recorded in OpLog with parent op linkage.
		var hookOps []*v1.Operation
		require.NoError(t, opLog.Query(oplog.Query{FlowID: &storedOp.FlowId}, func(o *v1.Operation) error {
			if runHook := o.GetOperationRunHook(); runHook != nil && runHook.GetParentOp() == storedOp.Id {
				hookOps = append(hookOps, o)
			}
			return nil
		}))
		assert.Len(t, hookOps, 4)
		for _, hop := range hookOps {
			assert.Equal(t, v1.OperationStatus_STATUS_SUCCESS, hop.Status)
		}
	})

	t.Run("check fails on auto unlock and triggers repo check error and any error hooks", func(t *testing.T) {
		resetPings(pings, mu)
		op, err := runTask(tasks.NewOneoffCheckTask(repoProto, time.Now()))
		require.Error(t, err)
		storedOp, err := opLog.Get(op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

		got := snapshotPings(pings, mu)
		assert.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))
		assert.Equal(t, 1, countByPath(got, "/repo-check-error/fail"))
		for _, ping := range got {
			assert.Contains(t, ping.Body, "Task: check for repo")
			assert.Contains(t, ping.Body, "Error: auto unlock repo")
		}
	})

	t.Run("prune fails on auto unlock and triggers repo prune error and any error hooks", func(t *testing.T) {
		resetPings(pings, mu)
		op, err := runTask(tasks.NewOneoffPruneTask(repoProto, time.Now()))
		require.Error(t, err)
		storedOp, err := opLog.Get(op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

		got := snapshotPings(pings, mu)
		assert.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))
		assert.Equal(t, 1, countByPath(got, "/repo-prune-error/fail"))
		for _, ping := range got {
			assert.Contains(t, ping.Body, "Task: prune repo")
			assert.Contains(t, ping.Body, "Error: auto unlock repo")
		}
	})

	t.Run("scheduled forget fails on auto unlock and triggers repo forget error and any error hooks", func(t *testing.T) {
		resetPings(pings, mu)
		op, err := runTask(tasks.NewOneoffRepoForgetTask(repoProto, time.Now()))
		require.Error(t, err)
		storedOp, err := opLog.Get(op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

		got := snapshotPings(pings, mu)
		assert.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))
		assert.Equal(t, 1, countByPath(got, "/repo-forget-error/fail"))
		for _, ping := range got {
			assert.Contains(t, ping.Body, "Task: scheduled forget for repo")
			assert.Contains(t, ping.Body, "Error: auto unlock repo")
		}
	})

	t.Run("oneoff forget fails on auto unlock and triggers both plan and repo error hooks", func(t *testing.T) {
		resetPings(pings, mu)
		op, err := runTask(tasks.NewOneoffForgetTask(repoProto, planProto.Id, 0, time.Now()))
		require.Error(t, err)
		storedOp, err := opLog.Get(op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

		got := snapshotPings(pings, mu)
		assert.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))
		assert.Equal(t, 1, countByPath(got, "/repo-forget-error/fail"))
		assert.Equal(t, 1, countByPath(got, "/plan-multi/fail"))
	})

	t.Run("stats and index snapshots trigger repo any error hook on inaccessible repo", func(t *testing.T) {
		resetPings(pings, mu)
		op, err := runTask(tasks.NewOneoffStatsTask(repoProto, time.Now()))
		require.Error(t, err)
		storedOp, err := opLog.Get(op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

		got := snapshotPings(pings, mu)
		require.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))
		assert.Contains(t, got[0].Body, "Task: stats for repo")

		resetPings(pings, mu)
		_, err = runTask(tasks.NewOneoffIndexSnapshotsTask(repoProto, time.Now()))
		require.Error(t, err)
		got = snapshotPings(pings, mu)
		require.Equal(t, 1, countByPath(got, "/repo-any-error/fail"))
		assert.Contains(t, got[0].Body, "Task: index snapshots for repo")
	})
}

func TestRunTaskSimulatedRclone403PlanOnlyHook(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	fakeRestic := filepath.Join(t.TempDir(), "restic")
	script := `#!/bin/sh
echo 'rclone: 2026/01/15 16:56:43 CRITICAL: Failed to create file system for "kdrive:/backup": read metadata failed: 403 Forbidden' >&2
echo 'Fatal: unable to open repository at rclone:kdrive:/backup: error talking HTTP to rclone: exit status 1' >&2
exit 1
`
	require.NoError(t, os.WriteFile(fakeRestic, []byte(script), 0o755))

	srv, pings, mu := newHookCaptureServer(t)

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:         "infomaniak-kdrive",
				Guid:       repoGUID,
				Uri:        "rclone:kdrive:/backup",
				Password:   "test",
				AutoUnlock: true,
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "daily",
				Repo:  "infomaniak-kdrive",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_ANY_ERROR,
							v1.Hook_CONDITION_UNKNOWN,
						},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/plan-only",
							},
						},
					},
				},
			},
		},
	}

	orch, opLog, _ := newTestOrch(t, cfg, fakeRestic)

	// Seed a stale completed backup so ScheduledBackupTask.Next() schedules immediately.
	oldEnd := time.Now().Add(-2 * time.Hour).UnixMilli()
	require.NoError(t, opLog.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          cfg.Repos[0].Id,
		RepoGuid:        cfg.Repos[0].Guid,
		PlanId:          cfg.Plans[0].Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: oldEnd - 1000,
		UnixTimeEndMs:   oldEnd,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}))

	st, err := orch.NewRun(tasks.NewScheduledBackupTask(cfg.Repos[0], cfg.Plans[0]), time.Now())
	require.NoError(t, err)
	require.NotNil(t, st.Op)

	err = orch.RunTask(context.Background(), st)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403 Forbidden")

	storedOp, err := opLog.Get(st.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

	got := snapshotPings(pings, mu)
	require.Len(t, got, 1)
	assert.Equal(t, "/plan-only/fail", got[0].Path)
	assert.Contains(t, got[0].Body, "403 Forbidden")
	assert.Contains(t, got[0].Body, `Task: backup for plan "daily"`)
	assert.Contains(t, got[0].Body, "Repo: infomaniak-kdrive")
}

func TestRunTaskInvalidRepoOrchestratorConfigTriggersHooks(t *testing.T) {
	t.Parallel()

	srv, pings, mu := newHookCaptureServer(t)

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:       "bad-flags-repo",
				Guid:     repoGUID,
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{`--broken "unclosed`}, // causes NewRepoOrchestrator to fail
				ForgetPolicy: &v1.ForgetPolicy{
					Retention: &v1.RetentionPolicy{
						Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/repo-err",
							},
						},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "plan1",
				Repo:  "bad-flags-repo",
				Paths: []string{t.TempDir()},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/plan-snap-err",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/plan-snap-end",
							},
						},
					},
				},
			},
		},
	}

	orch, _, _ := newTestOrch(t, cfg, filepath.Join(t.TempDir(), "restic"))
	st, err := orch.NewRun(tasks.NewOneoffBackupTask(cfg.Repos[0], cfg.Plans[0], time.Now(), false), time.Now())
	require.NoError(t, err)

	err = orch.RunTask(context.Background(), st)
	require.Error(t, err)

	got := snapshotPings(pings, mu)
	assert.Equal(t, 1, countByPath(got, "/repo-err/fail"))
	assert.Equal(t, 1, countByPath(got, "/plan-snap-err/fail"))
	// SNAPSHOT_START did not run because GetRepoOrchestrator failed first, so SNAPSHOT_END does not fire.
	assert.Equal(t, 0, countByPath(got, "/plan-snap-end/log"))
}

func TestRunTaskStartHookOnErrorCancelVsFatal(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var pings []recordedHookPing
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		pings = append(pings, recordedHookPing{Path: r.URL.Path, Body: string(body)})
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/failing-start") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:       "repo1",
				Guid:     repoGUID,
				Uri:      t.TempDir(),
				Password: "test",
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "plan-cancel",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_CANCEL,
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/failing-start",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/any-error",
							},
						},
					},
				},
			},
			{
				Id:    "plan-fatal",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						OnError:    v1.Hook_ON_ERROR_FATAL,
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/failing-start",
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL + "/any-error",
							},
						},
					},
				},
			},
		},
	}

	orch, opLog, _ := newTestOrch(t, cfg, filepath.Join(t.TempDir(), "restic"))

	t.Run("ON_ERROR_CANCEL does not trigger error handlers", func(t *testing.T) {
		resetPings(&pings, &mu)
		st, err := orch.NewRun(tasks.NewOneoffBackupTask(cfg.Repos[0], cfg.Plans[0], time.Now(), false), time.Now())
		require.NoError(t, err)
		err = orch.RunTask(context.Background(), st)
		require.Error(t, err)

		storedOp, err := opLog.Get(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, storedOp.Status)

		got := snapshotPings(&pings, &mu)
		assert.Equal(t, 1, countByPath(got, "/failing-start/start"))
		assert.Equal(t, 0, countByPath(got, "/any-error/fail"))
	})

	t.Run("ON_ERROR_FATAL triggers error handlers", func(t *testing.T) {
		resetPings(&pings, &mu)
		st, err := orch.NewRun(tasks.NewOneoffBackupTask(cfg.Repos[0], cfg.Plans[1], time.Now(), false), time.Now())
		require.NoError(t, err)
		err = orch.RunTask(context.Background(), st)
		require.Error(t, err)

		storedOp, err := opLog.Get(st.Op.Id)
		require.NoError(t, err)
		assert.Equal(t, v1.OperationStatus_STATUS_ERROR, storedOp.Status)

		got := snapshotPings(&pings, &mu)
		assert.Equal(t, 1, countByPath(got, "/failing-start/start"))
		assert.Equal(t, 1, countByPath(got, "/any-error/fail"))
	})
}

func TestRunTaskUserCancelSuppressesErrorHooksAndFiresSnapshotEnd(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	tmpDir := t.TempDir()
	startedMarker := filepath.Join(tmpDir, "backup-started")
	fakeRestic := filepath.Join(tmpDir, "restic")
	script := `#!/bin/sh
case "$1" in
  snapshots)
    echo '[]'
    exit 0
    ;;
  backup)
    touch "` + startedMarker + `"
    exec sleep 30
    ;;
  *)
    exit 0
    ;;
esac
`
	require.NoError(t, os.WriteFile(fakeRestic, []byte(script), 0o755))

	srv, pings, mu := newHookCaptureServer(t)
	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:       "repo1",
				Guid:     repoGUID,
				Uri:      t.TempDir(),
				Password: "test",
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "plan1",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/snap-start"},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/snap-err"},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/any-err"},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/snap-end"},
						},
					},
				},
			},
		},
	}

	orch, opLog, _ := newTestOrch(t, cfg, fakeRestic)
	st, err := orch.NewRun(tasks.NewOneoffBackupTask(cfg.Repos[0], cfg.Plans[0], time.Now(), false), time.Now())
	require.NoError(t, err)

	runDone := make(chan error, 1)
	go func() {
		runDone <- orch.RunTask(context.Background(), st)
	}()

	require.Eventually(t, func() bool {
		_, err := os.Stat(startedMarker)
		return err == nil
	}, 5*time.Second, 20*time.Millisecond, "fake restic backup never started")

	require.NoError(t, orch.CancelOperation(st.Op.Id, v1.OperationStatus_STATUS_USER_CANCELLED))

	err = <-runDone
	require.Error(t, err)

	storedOp, err := opLog.Get(st.Op.Id)
	require.NoError(t, err)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, storedOp.Status)

	got := snapshotPings(pings, mu)
	assert.Equal(t, 1, countByPath(got, "/snap-start/start"))
	assert.Equal(t, 1, countByPath(got, "/snap-end/log"))
	assert.Equal(t, 0, countByPath(got, "/snap-err/fail"))
	assert.Equal(t, 0, countByPath(got, "/any-err/fail"))
}

func TestRunTaskPostCompletionRetryHookDoesNotRerunBackup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	var backupCalls atomic.Int32
	tmpDir := t.TempDir()
	counterFile := filepath.Join(tmpDir, "count")
	fakeRestic := filepath.Join(tmpDir, "restic")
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
	require.NoError(t, os.WriteFile(fakeRestic, []byte(script), 0o755))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id:       "repo1",
				Guid:     repoGUID,
				Uri:      t.TempDir(),
				Password: "test",
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "plan1",
				Repo:  "repo1",
				Paths: []string{t.TempDir()},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						OnError:    v1.Hook_ON_ERROR_RETRY_1MINUTE,
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/end"},
						},
					},
				},
			},
		},
	}

	orch, _, _ := newTestOrch(t, cfg, fakeRestic)
	// Clear default scheduled tasks so queue assertions check only our task.
	orch.sched.queue.Reset()

	st, err := orch.NewRun(tasks.NewOneoffBackupTask(cfg.Repos[0], cfg.Plans[0], time.Now(), false), time.Now())
	require.NoError(t, err)
	err = orch.RunTask(context.Background(), st)
	require.Error(t, err)

	stc := run{
		ScheduledTask: st,
		priority:      tasks.TaskPriorityInteractive,
	}
	retried := orch.sched.done(&stc, err)
	assert.False(t, retried, "post-completion hook ON_ERROR_RETRY_* must not requeue backup task")
	for _, queued := range orch.sched.queue.GetAll() {
		assert.NotEqual(t, "backup", queued.Task.Type(), "backup task must not be re-queued for retry")
	}

	rawCount, readErr := os.ReadFile(counterFile)
	require.NoError(t, readErr)
	backupCalls.Store(int32(len(strings.Split(strings.TrimSpace(string(rawCount)), "\n"))))
	assert.Equal(t, int32(1), backupCalls.Load())
}

// A retried run starts clean: the previous attempt's hook executions are
// deleted and the operation says it is a retry.
func TestExecutorRetryClearsPreviousAttempt(t *testing.T) {
	repo := makeTestRepo(t, "repo1")
	cfg := config.NewDefaultConfig()
	cfg.Instance = "instance1"
	cfg.Repos = []*v1.Repo{repo}
	orch, log, _ := newTestOrch(t, cfg, "")
	task := newFakeTask(tasks.TaskTypeBackup, "repo1", tasks.PlanForSystemTasks, time.Hour)
	task.TaskRepo = repo
	st, err := orch.NewRun(task, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A hook run recorded by the previous attempt, and an unrelated one.
	hook := func(parent int64) *v1.Operation {
		return &v1.Operation{
			InstanceId: "instance1", RepoId: "repo1", RepoGuid: repo.Guid, PlanId: tasks.PlanForSystemTasks,
			FlowId: st.Op.FlowId, UnixTimeStartMs: 1, Status: v1.OperationStatus_STATUS_SUCCESS,
			Op: &v1.Operation_OperationRunHook{OperationRunHook: &v1.OperationRunHook{ParentOp: parent}},
		}
	}
	prev, other := hook(st.Op.Id), hook(st.Op.Id+1000)
	if err := log.Add(prev, other); err != nil {
		t.Fatal(err)
	}

	if err := orch.exec.run(context.Background(), st, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Get(prev.Id); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("previous attempt's hook op: want deleted, got %v", err)
	}
	if _, err := log.Get(other.Id); err != nil {
		t.Fatalf("another run's hook op was deleted: %v", err)
	}
	op, err := log.Get(st.Op.Id)
	if err != nil {
		t.Fatal(err)
	}
	if op.Status != v1.OperationStatus_STATUS_SUCCESS || !strings.Contains(op.DisplayMessage, "running after 1 retries") {
		t.Fatalf("retried op: status %v, message %q", op.Status, op.DisplayMessage)
	}
}
