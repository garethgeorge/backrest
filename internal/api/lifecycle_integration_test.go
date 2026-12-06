package api

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/testutil"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func copyRepoDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	}); err != nil {
		t.Fatalf("copyRepoDir(%q -> %q): %v", src, dst, err)
	}
}

// TestLifecycle_AutoInitMoveURIAndRefreshConfig exercises the full config, API,
// and orchestrator lifecycle:
// CheckRepoExists -> AddRepo (AutoInitialize=true, persisted AutoInitialize=false + Guid,
// unmutated caller request) -> initial backup -> moving the repository on disk ->
// SetConfig / Orchestrator.RefreshConfig() -> verifying backup & check use the new
// URI through a freshly invalidated RepoOrchestrator.
func TestLifecycle_AutoInitMoveURIAndRefreshConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	jsonStore := &config.JsonFileStore{Path: filepath.Join(dir, "config.json")}
	if err := jsonStore.Update(&v1.Config{
		Version:  migrations.CurrentVersion,
		Modno:    1,
		Instance: "lifecycle-instance",
	}); err != nil {
		t.Fatalf("seed config on disk: %v", err)
	}
	cfgMgr := &config.ConfigManager{Store: jsonStore}

	opstore, err := sqlitestore.NewSqliteStore(filepath.Join(dir, "oplog.sqlite"))
	if err != nil {
		t.Fatalf("NewSqliteStore() error = %v", err)
	}
	t.Cleanup(func() { _ = opstore.Close() })

	log, err := oplog.NewOpLog(opstore)
	if err != nil {
		t.Fatalf("NewOpLog() error = %v", err)
	}

	logStore, err := logstore.NewLogStore(filepath.Join(dir, "tasklogs"))
	if err != nil {
		t.Fatalf("NewLogStore() error = %v", err)
	}
	t.Cleanup(func() { _ = logStore.Close() })

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary() error = %v", err)
	}

	orch, err := orchestrator.NewOrchestrator(resticBin, cfgMgr, log, logStore)
	if err != nil {
		t.Fatalf("NewOrchestrator() error = %v", err)
	}

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-orchDone
	})

	handler := NewBackrestHandler(cfgMgr, syncapi.NewInMemoryPeerStateManager(), orch, log, logStore)

	repoBase := t.TempDir()
	repoDir1 := filepath.Join(repoBase, "repo-v1")
	repoDir2 := filepath.Join(repoBase, "repo-v2")
	repoDir3 := filepath.Join(repoBase, "repo-v3")
	backupDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(backupDataDir, "file1.txt"), []byte("initial data"), 0o644); err != nil {
		t.Fatalf("WriteFile(file1): %v", err)
	}

	// 1. CheckRepoExists before initialization must report Exists=false without mutating caller proto.
	reqRepo := &v1.Repo{
		Id:             "lifecycle-repo",
		Uri:            repoDir1,
		Password:       "lifecycle-secret",
		AutoInitialize: true,
		Flags:          []string{"--no-cache"},
	}
	origReqRepo := proto.Clone(reqRepo).(*v1.Repo)

	existsResp, err := handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
		Repo: reqRepo,
	}))
	if err != nil {
		t.Fatalf("CheckRepoExists(before init) error = %v", err)
	}
	if existsResp.Msg.Exists || existsResp.Msg.HostKeyUntrusted || existsResp.Msg.Error != "" {
		t.Fatalf("CheckRepoExists(before init) = %+v, want Exists=false", existsResp.Msg)
	}
	if !proto.Equal(reqRepo, origReqRepo) {
		t.Fatalf("CheckRepoExists mutated caller proto: got %+v, want %+v", reqRepo, origReqRepo)
	}

	// 2. AddRepo with AutoInitialize=true initializes restic repo, persists Guid and
	// AutoInitialize=false to disk, and leaves caller proto unmutated.
	addedResp, err := handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: reqRepo,
	}))
	if err != nil {
		t.Fatalf("AddRepo(AutoInitialize) error = %v", err)
	}
	if !proto.Equal(reqRepo, origReqRepo) {
		t.Fatalf("AddRepo mutated caller proto: got %+v, want %+v", reqRepo, origReqRepo)
	}
	if len(addedResp.Msg.Repos) != 1 {
		t.Fatalf("expected 1 repo in AddRepo response, got %d", len(addedResp.Msg.Repos))
	}
	repoGUID := addedResp.Msg.Repos[0].Guid
	if len(repoGUID) != 64 {
		t.Fatalf("expected 64-char Guid, got %q", repoGUID)
	}
	if addedResp.Msg.Repos[0].AutoInitialize {
		t.Fatalf("expected AutoInitialize=false in response")
	}

	persistedOnDisk, err := jsonStore.Get()
	if err != nil {
		t.Fatalf("jsonStore.Get() after AddRepo error = %v", err)
	}
	if len(persistedOnDisk.Repos) != 1 || persistedOnDisk.Repos[0].Guid != repoGUID || persistedOnDisk.Repos[0].AutoInitialize {
		t.Fatalf("unexpected persisted repo on disk: %+v", persistedOnDisk.Repos)
	}

	// 3. Configure a plan and run the first backup against repoDir1.
	cfgForPlan := proto.Clone(addedResp.Msg).(*v1.Config)
	cfgForPlan.Plans = []*v1.Plan{
		{
			Id:       "lifecycle-plan",
			Repo:     "lifecycle-repo",
			Paths:    []string{backupDataDir},
			Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
		},
	}
	if _, err := handler.SetConfig(ctx, connect.NewRequest(cfgForPlan)); err != nil {
		t.Fatalf("SetConfig(add plan) error = %v", err)
	}

	if _, err := handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "lifecycle-plan"})); err != nil {
		t.Fatalf("Backup(1) error = %v", err)
	}
	waitForIndexedCount := func(want int) {
		t.Helper()
		if err := testutil.Retry(t, ctx, func() error {
			count := 0
			for _, op := range getOperations(t, log) {
				if op.GetOperationIndexSnapshot() != nil && op.Status == v1.OperationStatus_STATUS_SUCCESS {
					count++
				}
			}
			if count < want {
				return errors.New("waiting for snapshot index operations")
			}
			return nil
		}); err != nil {
			t.Fatalf("snapshot index wait (want %d) failed: %v", want, err)
		}
	}

	waitForRepoUnlocked := func(repoDir string) {
		t.Helper()
		if err := testutil.Retry(t, ctx, func() error {
			locks, err := filepath.Glob(filepath.Join(repoDir, "locks", "*"))
			if err != nil {
				return err
			}
			if len(locks) > 0 {
				return errors.New("waiting for transient restic lock files to clear")
			}
			return nil
		}); err != nil {
			t.Fatalf("waiting for repo %q locks to clear: %v", repoDir, err)
		}
	}

	waitForIndexedCount(1)
	waitForRepoUnlocked(repoDir1)

	rorchV1, err := orch.GetRepoOrchestrator("lifecycle-repo")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(v1) error = %v", err)
	}
	if rorchV1.Config().GetUri() != repoDir1 {
		t.Fatalf("cached RepoOrchestrator URI = %q, want %q", rorchV1.Config().GetUri(), repoDir1)
	}

	// 4. Copy the repository to repoDir2 and delete repoDir1 so any stale cached URI fails.
	copyRepoDir(t, repoDir1, repoDir2)
	if err := os.RemoveAll(repoDir1); err != nil {
		t.Fatalf("RemoveAll(repoDir1): %v", err)
	}

	checkMovedResp, err := handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
		Repo: &v1.Repo{
			Id:       "lifecycle-repo",
			Guid:     repoGUID,
			Uri:      repoDir2,
			Password: "lifecycle-secret",
			Flags:    []string{"--no-cache"},
		},
	}))
	if err != nil {
		t.Fatalf("CheckRepoExists(moved) error = %v", err)
	}
	if !checkMovedResp.Msg.Exists || checkMovedResp.Msg.Error != "" {
		t.Fatalf("CheckRepoExists(moved) = %+v, want Exists=true and empty Error", checkMovedResp.Msg)
	}

	// Edit repo URI via SetConfig (persists on disk and refreshes orchestrator) and run Backup(2).
	curCfgResp, err := handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}
	editedCfg := proto.Clone(curCfgResp.Msg).(*v1.Config)
	editedCfg.Repos[0].Uri = repoDir2
	if _, err := handler.SetConfig(ctx, connect.NewRequest(editedCfg)); err != nil {
		t.Fatalf("SetConfig(move URI to v2) error = %v", err)
	}

	rorchV2, err := orch.GetRepoOrchestrator("lifecycle-repo")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(v2) error = %v", err)
	}
	if rorchV2 == rorchV1 {
		t.Fatalf("expected SetConfig URI change to invalidate cached RepoOrchestrator")
	}
	if rorchV2.Config().GetUri() != repoDir2 {
		t.Fatalf("RepoOrchestrator(v2) URI = %q, want %q", rorchV2.Config().GetUri(), repoDir2)
	}

	if err := os.WriteFile(filepath.Join(backupDataDir, "file2.txt"), []byte("post-move data"), 0o644); err != nil {
		t.Fatalf("WriteFile(file2): %v", err)
	}
	if _, err := handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "lifecycle-plan"})); err != nil {
		t.Fatalf("Backup(2) against moved repo error = %v", err)
	}
	waitForIndexedCount(2)

	snapsV2, err := handler.ListSnapshots(ctx, connect.NewRequest(&v1.ListSnapshotsRequest{RepoId: "lifecycle-repo"}))
	if err != nil {
		t.Fatalf("ListSnapshots(v2) error = %v", err)
	}
	if len(snapsV2.Msg.Snapshots) != 2 {
		t.Fatalf("expected 2 snapshots after post-move backup, got %d", len(snapsV2.Msg.Snapshots))
	}
	waitForRepoUnlocked(repoDir2)

	// 5. Move again to repoDir3, update ConfigManager directly, call Orchestrator.RefreshConfig(),
	// and verify TASK_CHECK executes against repoDir3 using a newly invalidated RepoOrchestrator.
	copyRepoDir(t, repoDir2, repoDir3)
	if err := os.RemoveAll(repoDir2); err != nil {
		t.Fatalf("RemoveAll(repoDir2): %v", err)
	}

	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		c.Repos[0].Uri = repoDir3
		c.Modno++
		return c, nil
	}); err != nil {
		t.Fatalf("cfgMgr.Transform(v3) error = %v", err)
	}
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("orch.RefreshConfig() error = %v", err)
	}

	rorchV3, err := orch.GetRepoOrchestrator("lifecycle-repo")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator(v3) error = %v", err)
	}
	if rorchV3 == rorchV2 {
		t.Fatalf("expected RefreshConfig() to invalidate cached RepoOrchestrator")
	}
	if rorchV3.Config().GetUri() != repoDir3 {
		t.Fatalf("RepoOrchestrator(v3) URI = %q, want %q", rorchV3.Config().GetUri(), repoDir3)
	}

	checkTaskResp, err := handler.DoRepoTask(ctx, connect.NewRequest(&v1.DoRepoTaskRequest{
		RepoId: "lifecycle-repo",
		Task:   v1.DoRepoTaskRequest_TASK_CHECK,
	}))
	if err != nil {
		t.Fatalf("DoRepoTask(TASK_CHECK) error = %v", err)
	}
	if err := testutil.Retry(t, ctx, func() error {
		op, err := log.Get(checkTaskResp.Msg.OperationId)
		if err != nil {
			return err
		}
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_INPROGRESS {
			return errors.New("check task still running")
		}
		if op.Status != v1.OperationStatus_STATUS_SUCCESS {
			t.Fatalf("TASK_CHECK failed with status %v: %s", op.Status, op.DisplayMessage)
		}
		return nil
	}); err != nil {
		t.Fatalf("waiting for TASK_CHECK completion: %v", err)
	}

	finalDiskCfg, err := jsonStore.Get()
	if err != nil {
		t.Fatalf("jsonStore.Get() final error = %v", err)
	}
	if finalDiskCfg.Repos[0].Uri != repoDir3 || finalDiskCfg.Repos[0].Guid != repoGUID || finalDiskCfg.Repos[0].AutoInitialize {
		t.Fatalf("unexpected final persisted repo on disk: %+v", finalDiskCfg.Repos[0])
	}
}
