package api

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/rusticinstaller"
	"github.com/garethgeorge/backrest/test/helpers"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func createSystemUnderTestWithRustic(t *testing.T, cfgMgr *config.ConfigManager, rusticBin string) systemUnderTest {
	t.Helper()
	dir := t.TempDir()
	cfg, err := cfgMgr.Get()
	if err != nil {
		t.Fatalf("config.Get: %v", err)
	}
	peerStateManager := syncapi.NewInMemoryPeerStateManager()
	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary: %v", err)
	}
	opstore, err := sqlitestore.NewSqliteStore(filepath.Join(dir, "oplog.sqlite"))
	if err != nil {
		t.Fatalf("NewSqliteStore: %v", err)
	}
	t.Cleanup(func() { opstore.Close() })
	opLog, err := oplog.NewOpLog(opstore)
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	ls, err := logstore.NewLogStore(filepath.Join(dir, "tasklogs"))
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { ls.Close() })

	engines := repo.NewEngineRegistry().Register(repo.EngineRestic, repo.EngineConfig{
		BinPath:      resticBin,
		VersionProbe: resticinstaller.GetResticVersion,
	})
	if rusticBin != "" {
		engines.Register(repo.EngineRustic, repo.EngineConfig{
			BinPath:      rusticBin,
			VersionProbe: rusticinstaller.GetRusticVersion,
		})
	}
	orch, err := orchestrator.NewOrchestratorWithEngines(engines, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestratorWithEngines: %v", err)
	}
	h := NewBackrestHandler(cfgMgr, peerStateManager, orch, opLog, ls)
	uiH := NewBackrestUIHandler(cfgMgr, orch, opLog, nil)
	return systemUnderTest{
		handler:   h,
		uiHandler: uiH,
		oplog:     opLog,
		opstore:   opstore,
		orch:      orch,
		logStore:  ls,
		config:    cfg,
	}
}

func TestGetCapabilities_API(t *testing.T) {
	ctx := context.Background()

	t.Run("rustic disabled", func(t *testing.T) {
		sut := createSystemUnderTestWithRustic(t, createConfigManager(&v1.Config{
			Instance: "inst",
		}), "")
		resp, err := sut.uiHandler.GetCapabilities(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetCapabilities() error = %v", err)
		}
		var resticInfo, rusticInfo *v1.CapabilitiesResponse_EngineInfo
		for _, e := range resp.Msg.Engines {
			switch e.Engine {
			case v1.Repo_ENGINE_RESTIC:
				resticInfo = e
			case v1.Repo_ENGINE_RUSTIC:
				rusticInfo = e
			}
		}
		if resticInfo == nil || !resticInfo.Available || resticInfo.Version == "" {
			t.Fatalf("expected restic available with version, got %+v", resticInfo)
		}
		if rusticInfo == nil || rusticInfo.Available {
			t.Fatalf("expected rustic unavailable, got %+v", rusticInfo)
		}
		if len(resp.Msg.HookTypes) == 0 {
			t.Fatalf("expected non-empty HookTypes in CapabilitiesResponse")
		}
	})

	t.Run("nil orchestrator still returns hook types", func(t *testing.T) {
		handler := &BackrestUIHandler{}
		resp, err := handler.GetCapabilities(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetCapabilities() error = %v", err)
		}
		if len(resp.Msg.HookTypes) == 0 {
			t.Fatalf("expected non-empty HookTypes when orchestrator is nil")
		}
	})

	t.Run("rustic enabled", func(t *testing.T) {
		rusticBin := helpers.RusticBinary(t)
		sut := createSystemUnderTestWithRustic(t, createConfigManager(&v1.Config{
			Instance: "inst",
		}), rusticBin)
		resp, err := sut.uiHandler.GetCapabilities(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetCapabilities() error = %v", err)
		}
		var rusticInfo *v1.CapabilitiesResponse_EngineInfo
		for _, e := range resp.Msg.Engines {
			if e.Engine == v1.Repo_ENGINE_RUSTIC {
				rusticInfo = e
			}
		}
		if rusticInfo == nil || !rusticInfo.Available || rusticInfo.Version == "" {
			t.Fatalf("expected rustic available with version, got %+v", rusticInfo)
		}
	})
}

func TestAddRepoAndCheckRepoExists_Rustic(t *testing.T) {
	t.Setenv(env.EnvVarEnableRustic, "")
	t.Setenv(env.EnvVarRusticBinPath, "")

	ctx := context.Background()
	repoDir := filepath.Join(t.TempDir(), "rustic-repo")

	t.Run("rejects rustic repo when rustic disabled", func(t *testing.T) {
		sut := createSystemUnderTestWithRustic(t, createConfigManager(&v1.Config{
			Instance: "inst",
		}), "")

		reqRepo := &v1.Repo{
			Id:       "rustic1",
			Engine:   v1.Repo_ENGINE_RUSTIC,
			Uri:      repoDir,
			Password: "pw",
		}
		_, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(reqRepo).(*v1.Repo),
		}))
		if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("CheckRepoExists() code = %v, want FailedPrecondition (err=%v)", connect.CodeOf(err), err)
		}

		_, err = sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(reqRepo).(*v1.Repo),
		}))
		if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("AddRepo() code = %v, want FailedPrecondition (err=%v)", connect.CodeOf(err), err)
		}
	})

	t.Run("rejects RESTIC_PASSWORD and allows full rustic CheckRepoExists + AddRepo + blocks engine switch", func(t *testing.T) {
		rusticBin := helpers.RusticBinary(t)
		sut := createSystemUnderTestWithRustic(t, createConfigManager(&v1.Config{
			Instance: "inst",
		}), rusticBin)

		// Reject RESTIC_PASSWORD on a rustic repo.
		badRepo := &v1.Repo{
			Id:     "rustic1",
			Engine: v1.Repo_ENGINE_RUSTIC,
			Uri:    repoDir,
			Env:    []string{"RESTIC_PASSWORD=wrong-engine-var"},
		}
		_, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: badRepo}))
		if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("expected InvalidArgument when using RESTIC_PASSWORD on rustic repo, got code=%v err=%v", connect.CodeOf(err), err)
		}

		// Valid rustic repo -> CheckRepoExists=false before init.
		goodRepo := &v1.Repo{
			Id:       "rustic1",
			Engine:   v1.Repo_ENGINE_RUSTIC,
			Uri:      repoDir,
			Password: "rustic-api-password",
			Flags:    []string{"--no-cache"},
		}
		checkBefore, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(goodRepo).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists(before) error = %v", err)
		}
		if checkBefore.Msg.Exists {
			t.Fatalf("expected Exists=false before init")
		}

		// AddRepo initializes repo and stamps GUID.
		cfgAfter, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(goodRepo).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if len(cfgAfter.Msg.Repos) != 1 || cfgAfter.Msg.Repos[0].Engine != v1.Repo_ENGINE_RUSTIC || cfgAfter.Msg.Repos[0].Guid == "" {
			t.Fatalf("unexpected repo after AddRepo: %+v", cfgAfter.Msg.Repos)
		}

		// CheckRepoExists after init -> Exists=true.
		checkAfter, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(goodRepo).(*v1.Repo),
		}))
		if err != nil || !checkAfter.Msg.Exists {
			t.Fatalf("expected Exists=true after AddRepo, got msg=%+v err=%v", checkAfter.Msg, err)
		}

		// Switching engine on existing repo is rejected.
		switched := proto.Clone(cfgAfter.Msg.Repos[0]).(*v1.Repo)
		switched.Engine = v1.Repo_ENGINE_RESTIC
		_, err = sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: switched}))
		if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "cannot change engine") {
			t.Fatalf("expected InvalidArgument engine switch error, got code=%v err=%v", connect.CodeOf(err), err)
		}
	})

	t.Run("allows switching engine while repo is pending, forbids after initialization", func(t *testing.T) {
		rusticBin := helpers.RusticBinary(t)
		sut := createSystemUnderTestWithRustic(t, createConfigManager(&v1.Config{
			Instance: "inst",
		}), rusticBin)

		pendingDir := filepath.Join(t.TempDir(), "pending-engine-switch")

		// Save as pending restic repo.
		savedPending, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "switchable",
				Engine:   v1.Repo_ENGINE_RESTIC,
				Uri:      pendingDir,
				Password: "switch-pw",
				Flags:    []string{"--no-cache"},
			},
			SkipInit: true,
		}))
		if err != nil {
			t.Fatalf("AddRepo(pending restic) error = %v", err)
		}
		if savedPending.Msg.Repos[0].Guid != "" || savedPending.Msg.Repos[0].Engine != v1.Repo_ENGINE_RESTIC {
			t.Fatalf("unexpected pending restic repo: %+v", savedPending.Msg.Repos[0])
		}

		// Switch engine to rustic while still pending (skip_init=true).
		toRusticPending := proto.Clone(savedPending.Msg.Repos[0]).(*v1.Repo)
		toRusticPending.Engine = v1.Repo_ENGINE_RUSTIC
		switchedPending, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     toRusticPending,
			SkipInit: true,
		}))
		if err != nil {
			t.Fatalf("AddRepo(switch pending to rustic) error = %v", err)
		}
		if switchedPending.Msg.Repos[0].Guid != "" || switchedPending.Msg.Repos[0].Engine != v1.Repo_ENGINE_RUSTIC {
			t.Fatalf("unexpected switched pending repo: %+v", switchedPending.Msg.Repos[0])
		}

		// Initialize synchronously as rustic.
		initialized, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     proto.Clone(switchedPending.Msg.Repos[0]).(*v1.Repo),
			SkipInit: false,
		}))
		if err != nil {
			t.Fatalf("AddRepo(init switched rustic) error = %v", err)
		}
		if len(initialized.Msg.Repos[0].Guid) != 64 || initialized.Msg.Repos[0].Engine != v1.Repo_ENGINE_RUSTIC {
			t.Fatalf("unexpected initialized rustic repo: %+v", initialized.Msg.Repos[0])
		}

		// Once initialized, switching engine back to restic must fail.
		backToRestic := proto.Clone(initialized.Msg.Repos[0]).(*v1.Repo)
		backToRestic.Engine = v1.Repo_ENGINE_RESTIC
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: backToRestic,
		})); err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "cannot change engine") {
			t.Fatalf("expected InvalidArgument engine switch error after init, got code=%v err=%v", connect.CodeOf(err), err)
		}
	})

	t.Run("TOCTOU race inside Transform rejects engine switch if pending repo concurrently initialized", func(t *testing.T) {
		rusticBin := helpers.RusticBinary(t)
		repoDir := filepath.Join(t.TempDir(), "toctou-engine-repo")
		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "inst",
			Repos: []*v1.Repo{
				{
					Id:       "race-engine",
					Engine:   v1.Repo_ENGINE_RESTIC,
					Uri:      repoDir,
					Guid:     "",
					Password: "pw",
					Flags:    []string{"--no-cache"},
				},
			},
		})
		sut := createSystemUnderTestWithRustic(t, cfgMgr, rusticBin)
		intercept := &interceptTransformStore{ConfigStore: cfgMgr}
		sut.handler.config = intercept

		committedGUID := strings.Repeat("b", 64)
		intercept.beforeTransform = func() {
			if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
				c.Repos[0].Guid = committedGUID
				c.Modno++
				return c, nil
			}); err != nil {
				t.Errorf("concurrent init commit failed: %v", err)
			}
		}

		_, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "race-engine",
				Engine:   v1.Repo_ENGINE_RUSTIC,
				Uri:      filepath.Join(t.TempDir(), "rustic-dir"),
				Password: "pw",
				Flags:    []string{"--no-cache"},
			},
			SkipInit: false,
		}))
		if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "cannot change engine") {
			t.Fatalf("expected InvalidArgument engine switch TOCTOU error, got code=%v err=%v", connect.CodeOf(err), err)
		}
	})
}
