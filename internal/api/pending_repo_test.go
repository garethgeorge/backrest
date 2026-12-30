package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/testutil"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// interceptTransformStore wraps a ConfigStore and runs beforeTransform right
// before delegating Transform to simulate deterministic TOCTOU races between
// AddRepo's pre-I/O check and its atomic config commit.
type interceptTransformStore struct {
	config.ConfigStore
	mu              sync.Mutex
	beforeTransform func()
}

func (s *interceptTransformStore) Transform(fn func(*v1.Config) (*v1.Config, error)) error {
	s.mu.Lock()
	hook := s.beforeTransform
	s.beforeTransform = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return s.ConfigStore.Transform(fn)
}

func TestAddRepo_SkipInitAndPendingLifecycle(t *testing.T) {
	t.Run("skip_init saves pending repo with AutoInitialize=false, skips immediate IndexSnapshots, and schedules ephemeral allowInit=true InitializeTask", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
		defer cancel()

		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "pending-inst",
		})
		sut := createSystemUnderTest(t, cfgMgr)

		repoDir := filepath.Join(t.TempDir(), "deferred-init-repo")
		forgedGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
		reqRepo := &v1.Repo{
			Id:             "deferred-repo",
			Uri:            repoDir,
			Guid:           forgedGUID,
			Password:       "secret-pass",
			AutoInitialize: true,
			Flags:          []string{"--no-cache"},
		}
		origReq := proto.Clone(reqRepo).(*v1.Repo)

		resp, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     reqRepo,
			SkipInit: true,
		}))
		if err != nil {
			t.Fatalf("AddRepo(skip_init=true) error = %v", err)
		}
		if !proto.Equal(reqRepo, origReq) {
			t.Fatalf("AddRepo mutated caller req.Msg.Repo")
		}
		if len(resp.Msg.Repos) != 1 {
			t.Fatalf("expected 1 repo in response, got %d", len(resp.Msg.Repos))
		}
		saved := resp.Msg.Repos[0]
		if saved.Guid != "" {
			t.Fatalf("expected empty Guid for pending repo, got %q", saved.Guid)
		}
		if saved.AutoInitialize {
			t.Fatalf("expected AutoInitialize=false persisted for skip_init repo, got true")
		}
		if _, statErr := os.Stat(repoDir); !os.IsNotExist(statErr) {
			t.Fatalf("expected repoDir not to be created synchronously during skip_init, statErr=%v", statErr)
		}

		// While orchestrator loop has not started yet, there should be a single
		// pending OperationInitialize and zero OperationIndexSnapshot rows.
		opsBeforeRun := getOperations(t, sut.oplog)
		var initOps, indexOps int
		for _, op := range opsBeforeRun {
			if op.GetOperationInitialize() != nil {
				initOps++
				if op.RepoId != "deferred-repo" || op.RepoGuid != "" {
					t.Fatalf("unexpected pending init op metadata: repo_id=%q repo_guid=%q", op.RepoId, op.RepoGuid)
				}
			}
			if op.GetOperationIndexSnapshot() != nil {
				indexOps++
			}
		}
		if initOps != 1 {
			t.Fatalf("expected 1 queued OperationInitialize after AddRepo(skip_init=true), got %d", initOps)
		}
		if indexOps != 0 {
			t.Fatalf("expected 0 OperationIndexSnapshot while pending, got %d", indexOps)
		}

		// Start orchestrator loop: the ephemeral allowInit=true InitializeTask
		// should initialize repoDir even though persisted AutoInitialize=false,
		// commit its real 64-char GUID, and transition it to an active repo.
		orchDone := make(chan struct{})
		go func() {
			defer close(orchDone)
			sut.orch.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-orchDone
		})

		var resolvedGUID string
		if err := testutil.Retry(t, ctx, func() error {
			r, err := sut.orch.GetRepo("deferred-repo")
			if err != nil {
				return fmt.Errorf("waiting for deferred-repo activation: %w", err)
			}
			if len(r.GetGuid()) != 64 {
				return fmt.Errorf("expected 64-char guid, got %q", r.GetGuid())
			}
			resolvedGUID = r.GetGuid()
			return nil
		}); err != nil {
			t.Fatalf("ephemeral InitializeTask did not resolve pending repo: %v", err)
		}

		persisted, err := cfgMgr.Get()
		if err != nil {
			t.Fatalf("cfgMgr.Get: %v", err)
		}
		if persisted.Repos[0].Guid != resolvedGUID || persisted.Repos[0].AutoInitialize {
			t.Fatalf("unexpected persisted repo after activation: guid=%q autoInit=%v", persisted.Repos[0].Guid, persisted.Repos[0].AutoInitialize)
		}
	})

	t.Run("skip_init works with nil orchestrator fallback", func(t *testing.T) {
		t.Parallel()

		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "nil-orch",
		})
		handler := NewBackrestHandler(cfgMgr, syncapi.NewInMemoryPeerStateManager(), nil, nil, nil)

		resp, err := handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:             "pending-nil-orch",
				Uri:            filepath.Join(t.TempDir(), "not-created"),
				Password:       "pw",
				AutoInitialize: true,
			},
			SkipInit: true,
		}))
		if err != nil {
			t.Fatalf("AddRepo(skip_init=true, nil orch) error = %v", err)
		}
		if len(resp.Msg.Repos) != 1 || resp.Msg.Repos[0].Guid != "" || resp.Msg.Repos[0].AutoInitialize {
			t.Fatalf("unexpected saved repo: %+v", resp.Msg.Repos)
		}
	})

	t.Run("skip_init rejects already-initialized repos on both same-URI edits and URI changes", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()

		repoDir := filepath.Join(t.TempDir(), "init-repo")
		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		added, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "active-repo",
				Uri:      repoDir,
				Password: "secret",
				Flags:    []string{"--no-cache"},
			},
		}))
		if err != nil {
			t.Fatalf("AddRepo(initial) error = %v", err)
		}
		saved := added.Msg.Repos[0]

		// Same-URI edit with skip_init=true must fail with FailedPrecondition.
		sameURI := proto.Clone(saved).(*v1.Repo)
		sameURI.AutoUnlock = true
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     sameURI,
			SkipInit: true,
		})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("AddRepo(skip_init=true, same URI on initialized repo): got code %v (err=%v), want FailedPrecondition", connect.CodeOf(err), err)
		}

		// URI-change edit with skip_init=true must also fail with FailedPrecondition.
		diffURI := proto.Clone(saved).(*v1.Repo)
		diffURI.Uri = filepath.Join(t.TempDir(), "other-dir")
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     diffURI,
			SkipInit: true,
		})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("AddRepo(skip_init=true, URI change on initialized repo): got code %v (err=%v), want FailedPrecondition", connect.CodeOf(err), err)
		}
	})

	t.Run("TOCTOU race inside Transform rejects skip_init if pending repo concurrently initialized", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()

		repoDir := filepath.Join(t.TempDir(), "race-dir")
		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "toctou-inst",
			Repos: []*v1.Repo{
				{
					Id:       "race-repo",
					Uri:      repoDir,
					Guid:     "",
					Password: "secret",
					Flags:    []string{"--no-cache"},
				},
			},
		})
		sut := createSystemUnderTest(t, cfgMgr)
		intercept := &interceptTransformStore{ConfigStore: cfgMgr}
		sut.handler.config = intercept

		committedGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
		intercept.beforeTransform = func() {
			if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
				c.Repos[0].Guid = committedGUID
				c.Modno++
				return c, nil
			}); err != nil {
				t.Errorf("simulated concurrent InitializeTask commit failed: %v", err)
			}
		}

		_, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "race-repo",
				Uri:      repoDir,
				Password: "updated-password",
				Flags:    []string{"--no-cache"},
			},
			SkipInit: true,
		}))
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("expected CodeFailedPrecondition on TOCTOU skip_init race, got code=%v err=%v", connect.CodeOf(err), err)
		}

		persisted, err := cfgMgr.Get()
		if err != nil {
			t.Fatalf("cfgMgr.Get: %v", err)
		}
		if persisted.Repos[0].Guid != committedGUID {
			t.Fatalf("expected committed GUID %q preserved after TOCTOU rejection, got %q", committedGUID, persisted.Repos[0].Guid)
		}
		if persisted.Repos[0].Password != "secret" {
			t.Fatalf("expected original password preserved after TOCTOU rejection, got %q", persisted.Repos[0].Password)
		}
	})

	t.Run("TOCTOU race inside Transform rejects concurrent removal of same repo", func(t *testing.T) {
		t.Parallel()
		repoDir := filepath.Join(t.TempDir(), "race-dir")
		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "race-inst",
			Repos:    []*v1.Repo{{Id: "race-repo", Uri: repoDir, Password: "secret", Flags: []string{"--no-cache"}}},
		})
		sut := createSystemUnderTest(t, cfgMgr)
		sut.handler.config = &interceptTransformStore{
			ConfigStore: cfgMgr,
			beforeTransform: func() {
				if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
					c.Repos = nil
					c.Modno++
					return c, nil
				}); err != nil {
					t.Errorf("concurrent transform failed: %v", err)
				}
			},
		}
		_, err := sut.handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
			Repo:     &v1.Repo{Id: "race-repo", Uri: repoDir, Password: "secret", Flags: []string{"--no-cache", "--verbose"}},
			SkipInit: true,
		}))
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("code = %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		if persisted, err := cfgMgr.Get(); err != nil || len(persisted.Repos) != 0 {
			t.Fatalf("expected removed repo not resurrected: repos=%d err=%v", len(persisted.GetRepos()), err)
		}
	})

	t.Run("allows editing password while pending (both sealed preservation and replacement)", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()

		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "edit-pw-inst",
		})
		sut := createSystemUnderTest(t, cfgMgr)

		repoDir := filepath.Join(t.TempDir(), "pending-edit-pw")
		savedResp, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "p-repo",
				Uri:      repoDir,
				Password: "initial-password",
				Flags:    []string{"--no-cache"},
			},
			SkipInit: true,
		}))
		if err != nil {
			t.Fatalf("AddRepo(skip_init=true) error = %v", err)
		}

		// Edit flags while keeping the sealed password token returned by the API.
		sealedEdit := proto.Clone(savedResp.Msg.Repos[0]).(*v1.Repo)
		sealedEdit.AutoUnlock = true
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     sealedEdit,
			SkipInit: true,
		})); err != nil {
			t.Fatalf("AddRepo(edit pending keeping sealed password) error = %v", err)
		}
		persisted, _ := cfgMgr.Get()
		if persisted.Repos[0].Password != "initial-password" || !persisted.Repos[0].AutoUnlock {
			t.Fatalf("expected unsealed initial password + AutoUnlock=true, got pw=%q autoUnlock=%v", persisted.Repos[0].Password, persisted.Repos[0].AutoUnlock)
		}

		// Replace password while still pending, then initialize synchronously.
		pwEdit := proto.Clone(savedResp.Msg.Repos[0]).(*v1.Repo)
		pwEdit.Password = "new-password"
		finalResp, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo:     pwEdit,
			SkipInit: false,
		}))
		if err != nil {
			t.Fatalf("AddRepo(replace pending password + init) error = %v", err)
		}
		if len(finalResp.Msg.Repos[0].Guid) != 64 {
			t.Fatalf("expected 64-char Guid after sync init, got %q", finalResp.Msg.Repos[0].Guid)
		}
		persisted, _ = cfgMgr.Get()
		if persisted.Repos[0].Password != "new-password" {
			t.Fatalf("expected updated password persisted, got %q", persisted.Repos[0].Password)
		}
	})

	t.Run("skip_init still enforces static validation and engine availability", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "val-inst",
		}))

		cases := []struct {
			name     string
			repo     *v1.Repo
			wantCode connect.Code
		}{
			{
				name: "invalid repo ID",
				repo: &v1.Repo{
					Id:       "_reserved_",
					Uri:      "/tmp/a",
					Password: "pw",
				},
				wantCode: connect.CodeInvalidArgument,
			},
			{
				name: "empty URI",
				repo: &v1.Repo{
					Id:       "valid-id",
					Uri:      "",
					Password: "pw",
				},
				wantCode: connect.CodeInvalidArgument,
			},
			{
				name: "malformed secret syntax",
				repo: &v1.Repo{
					Id:       "valid-id",
					Uri:      "/tmp/a",
					Password: "${invalid-var-name}",
				},
				wantCode: connect.CodeInvalidArgument,
			},
			{
				name: "rustic unavailable when disabled",
				repo: &v1.Repo{
					Id:       "rustic-disabled",
					Engine:   v1.Repo_ENGINE_RUSTIC,
					Uri:      "/tmp/a",
					Password: "pw",
				},
				wantCode: connect.CodeFailedPrecondition,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
					Repo:     tc.repo,
					SkipInit: true,
				}))
				if err == nil || connect.CodeOf(err) != tc.wantCode {
					t.Fatalf("AddRepo(skip_init=true) got code=%v (err=%v), want %v", connect.CodeOf(err), err, tc.wantCode)
				}
			})
		}
	})

	t.Run("no orphan OperationInitialize on unsaved click-1 Init failure", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "orphan-test",
		}))

		// Seed a pre-existing empty-GUID OperationInitialize for an unrelated repo
		// to verify cleanup removes ONLY the failed op created by this AddRepo call.
		unrelatedOp := &v1.Operation{
			InstanceId:      "orphan-test",
			RepoId:          "other-pending",
			RepoGuid:        "",
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_ERROR,
			UnixTimeStartMs: time.Now().Add(-time.Minute).UnixMilli(),
			UnixTimeEndMs:   time.Now().Add(-time.Minute).UnixMilli(),
			Op:              &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}},
		}
		if err := sut.oplog.Add(unrelatedOp); err != nil {
			t.Fatalf("oplog.Add(unrelatedOp): %v", err)
		}

		// Subscribe to oplog events to verify InitializeRepo actually created an
		// OperationInitialize row and cleaned it up on failure.
		sub := sut.oplog.Subscribe()
		defer sut.oplog.Unsubscribe(sub)

		// Create a directory with no `config` file (so restic Exists() immediately
		// returns ErrRepoNotFound) but with a regular file blocking `data` (so
		// restic Init() immediately fails without retrying).
		badRepoDir := filepath.Join(t.TempDir(), "broken-init-dir")
		if err := os.MkdirAll(badRepoDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badRepoDir, "data"), []byte("blocker"), 0600); err != nil {
			t.Fatal(err)
		}

		_, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "unsaved-fail-repo",
				Uri:      badRepoDir,
				Password: "secret",
				Flags:    []string{"--no-cache"},
			},
			SkipInit: false,
		}))
		if err == nil {
			t.Fatal("expected AddRepo(skip_init=false) to fail when restic init cannot create data dir")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "failed to initialize repo") {
			t.Fatalf("expected error containing 'failed to initialize repo', got: %v", err)
		}
		if code := connect.CodeOf(err); code == connect.CodeInvalidArgument || code == connect.CodeFailedPrecondition {
			t.Fatalf("expected non-validation/non-precondition error code so UI can offer save-as-pending, got %v (err=%v)", code, err)
		}
		var sawAdded, sawDeleted bool
		for _, ev := range sub.Drain() {
			for _, op := range ev.Ops {
				if op.RepoId == "unsaved-fail-repo" && op.GetOperationInitialize() != nil {
					if ev.Event == oplog.OPERATION_ADDED {
						sawAdded = true
					}
					if ev.Event == oplog.OPERATION_DELETED {
						sawDeleted = true
					}
				}
			}
		}
		if !sawAdded || !sawDeleted {
			t.Fatalf("expected OperationInitialize to be created during Init and deleted on failure (sawAdded=%v sawDeleted=%v)", sawAdded, sawDeleted)
		}

		// Verify zero OperationInitialize rows exist for unsaved-fail-repo while unrelatedOp remains.
		ops := getOperations(t, sut.oplog)
		if len(ops) != 1 || ops[0].Id != unrelatedOp.Id {
			t.Fatalf("expected only unrelatedOp (%d) in oplog, got %+v", unrelatedOp.Id, ops)
		}
	})
}

func TestAddRepo_SkipInitWithUnexpandedSecrets(t *testing.T) {
	// Not parallel because subtests use t.Setenv.
	t.Setenv("RESTIC_PASSWORD", "")
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")
	t.Setenv("BACKREST_TEST_EMPTY_SECRET", "")

	ctx := context.Background()
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "secret-pending-inst",
	}))

	missingSecretFile := filepath.Join(t.TempDir(), "unmounted", "password.txt")

	// Click 1 (skip_init=false) with valid unmounted secret ref fails with a
	// non-InvalidArgument, non-FailedPrecondition error so UI can offer Save as pending.
	_, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:       "secret-repo",
			Uri:      filepath.Join(t.TempDir(), "repo"),
			Password: "${file:" + missingSecretFile + "}",
			Flags:    []string{"--no-cache"},
		},
		SkipInit: false,
	}))
	if err == nil {
		t.Fatal("expected skip_init=false to fail for unmounted secret file")
	}
	if code := connect.CodeOf(err); code == connect.CodeInvalidArgument || code == connect.CodeFailedPrecondition {
		t.Fatalf("expected non-validation/non-precondition code on unmounted secret in skip_init=false, got %v (err=%v)", code, err)
	}

	// Click 2 (skip_init=true) accepts unmounted syntax-valid file and env secrets.
	resp, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:       "secret-repo",
			Uri:      "s3:${BACKREST_TEST_UNSET_HOST}/bucket",
			Password: "${file:" + missingSecretFile + "}",
			Flags:    []string{"--no-cache"},
		},
		SkipInit: true,
	}))
	if err != nil {
		t.Fatalf("AddRepo(skip_init=true) with unmounted valid secret refs failed: %v", err)
	}
	if len(resp.Msg.Repos) != 1 || resp.Msg.Repos[0].Guid != "" || resp.Msg.Repos[0].AutoInitialize {
		t.Fatalf("unexpected saved secret-repo: %+v", resp.Msg.Repos)
	}

	// Env-provided unexpanded RESTIC_PASSWORD also passes skip_init=true.
	if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:    "env-secret-repo",
			Uri:   filepath.Join(t.TempDir(), "repo2"),
			Env:   []string{"RESTIC_PASSWORD=${BACKREST_TEST_UNSET_PW}"},
			Flags: []string{"--no-cache"},
		},
		SkipInit: true,
	})); err != nil {
		t.Fatalf("AddRepo(skip_init=true) with unset env RESTIC_PASSWORD failed: %v", err)
	}

	// Missing password source is STILL rejected even when URI has an unmounted secret.
	if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:    "no-pw-secret-uri",
			Uri:   "s3:${BACKREST_TEST_UNSET_HOST}/bucket",
			Flags: []string{"--no-cache"},
		},
		SkipInit: true,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for missing password with unmounted URI secret, got code=%v err=%v", connect.CodeOf(err), err)
	}

	// Explicitly empty resolvable env secret is STILL rejected with CodeInvalidArgument.
	if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:       "empty-secret-pw",
			Uri:      filepath.Join(t.TempDir(), "repo3"),
			Password: "${BACKREST_TEST_EMPTY_SECRET}",
			Flags:    []string{"--no-cache"},
		},
		SkipInit: true,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for empty resolved secret password, got code=%v err=%v", connect.CodeOf(err), err)
	}
}

func TestPendingRepo_OperationRPCsReturnFailedPrecondition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	srcDir := t.TempDir()
	cfgMgr := createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "pending-rpc-test",
		Repos: []*v1.Repo{
			{
				Id:       "pending-repo",
				Uri:      filepath.Join(t.TempDir(), "uninit"),
				Guid:     "",
				Password: "secret",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:       "pending-plan",
				Repo:     "pending-repo",
				Paths:    []string{srcDir},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			},
		},
	})
	sut := createSystemUnderTest(t, cfgMgr)

	assertPendingErr := func(t *testing.T, name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error for pending repo, got nil", name)
		}
		if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition {
			t.Fatalf("%s: got code %v (err=%v), want CodeFailedPrecondition", name, got, err)
		}
		if !strings.Contains(err.Error(), `repository "pending-repo" is pending initialization`) {
			t.Fatalf("%s: unexpected error message: %v", name, err)
		}
	}

	_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "pending-plan"}))
	assertPendingErr(t, "Backup", err)

	_, err = sut.handler.DoRepoTask(ctx, connect.NewRequest(&v1.DoRepoTaskRequest{
		RepoId: "pending-repo",
		Task:   v1.DoRepoTaskRequest_TASK_INDEX_SNAPSHOTS,
	}))
	assertPendingErr(t, "DoRepoTask", err)

	_, err = sut.handler.RunCommand(ctx, connect.NewRequest(&v1.RunCommandRequest{
		RepoId:  "pending-repo",
		Command: "snapshots",
	}))
	assertPendingErr(t, "RunCommand", err)

	_, err = sut.handler.ListSnapshots(ctx, connect.NewRequest(&v1.ListSnapshotsRequest{
		RepoId: "pending-repo",
	}))
	assertPendingErr(t, "ListSnapshots", err)

	_, err = sut.handler.ListSnapshotFiles(ctx, connect.NewRequest(&v1.ListSnapshotFilesRequest{
		RepoId:     "pending-repo",
		SnapshotId: "latest",
		Path:       "/",
	}))
	assertPendingErr(t, "ListSnapshotFiles", err)

	_, err = sut.handler.Forget(ctx, connect.NewRequest(&v1.ForgetRequest{
		RepoId: "pending-repo",
		PlanId: "pending-plan",
	}))
	assertPendingErr(t, "Forget", err)

	_, err = sut.handler.Restore(ctx, connect.NewRequest(&v1.RestoreSnapshotRequest{
		RepoId:     "pending-repo",
		PlanId:     "pending-plan",
		SnapshotId: "latest",
		Target:     filepath.Join(t.TempDir(), "restore-target"),
	}))
	assertPendingErr(t, "Restore", err)

	_, err = sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
		PlanId:          "pending-plan",
		DurationSeconds: 600,
	}))
	assertPendingErr(t, "PausePlan", err)

	// Genuinely missing repos/plans must still return CodeNotFound.
	if _, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "missing-plan"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("Backup(missing-plan): got %v (err=%v), want CodeNotFound", connect.CodeOf(err), err)
	}
	if _, err := sut.handler.DoRepoTask(ctx, connect.NewRequest(&v1.DoRepoTaskRequest{RepoId: "missing-repo", Task: v1.DoRepoTaskRequest_TASK_UNLOCK})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("DoRepoTask(missing-repo): got %v (err=%v), want CodeNotFound", connect.CodeOf(err), err)
	}
	if _, err := sut.handler.RunCommand(ctx, connect.NewRequest(&v1.RunCommandRequest{RepoId: "missing-repo", Command: "snapshots"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("RunCommand(missing-repo): got %v (err=%v), want CodeNotFound", connect.CodeOf(err), err)
	}
	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{PlanId: "missing-plan", DurationSeconds: 60})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("PausePlan(missing-plan): got %v (err=%v), want CodeNotFound", connect.CodeOf(err), err)
	}
}

func TestPendingRepo_GetOperationsClearHistoryAndRemoveRepoIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cfgMgr := createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "iso-inst",
		Repos: []*v1.Repo{
			{Id: "pending-a", Uri: filepath.Join(t.TempDir(), "a"), Password: "pw"},
			{Id: "pending-b", Uri: filepath.Join(t.TempDir(), "b"), Password: "pw"},
		},
	})
	sut := createSystemUnderTest(t, cfgMgr)

	nowMs := time.Now().UnixMilli()
	opA := &v1.Operation{
		InstanceId:      "iso-inst",
		RepoId:          "pending-a",
		RepoGuid:        "",
		PlanId:          tasks.PlanForSystemTasks,
		Status:          v1.OperationStatus_STATUS_ERROR,
		UnixTimeStartMs: nowMs - 2000,
		UnixTimeEndMs:   nowMs - 1000,
		Op:              &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}},
	}
	opB := &v1.Operation{
		InstanceId:      "iso-inst",
		RepoId:          "pending-b",
		RepoGuid:        "",
		PlanId:          tasks.PlanForSystemTasks,
		Status:          v1.OperationStatus_STATUS_ERROR,
		UnixTimeStartMs: nowMs - 2000,
		UnixTimeEndMs:   nowMs - 1000,
		Op:              &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}},
	}
	if err := sut.oplog.Add(opA, opB); err != nil {
		t.Fatalf("oplog.Add: %v", err)
	}

	// GetOperations with OpSelector.RepoId isolates pending-a from pending-b
	// (including the default STATUS_PENDING OperationInitialize queued on startup).
	gotA, err := sut.handler.GetOperations(ctx, connect.NewRequest(&v1.GetOperationsRequest{
		Selector: &v1.OpSelector{
			InstanceId: proto.String("iso-inst"),
			RepoGuid:   proto.String(""),
			RepoId:     proto.String("pending-a"),
		},
	}))
	if err != nil {
		t.Fatalf("GetOperations(pending-a): %v", err)
	}
	if len(gotA.Msg.Operations) != 2 {
		t.Fatalf("expected 2 ops for pending-a (startup pending + opA), got %d: %+v", len(gotA.Msg.Operations), gotA.Msg.Operations)
	}
	var sawOpA bool
	for _, op := range gotA.Msg.Operations {
		if op.RepoId != "pending-a" {
			t.Fatalf("GetOperations(pending-a) leaked op from %q: %+v", op.RepoId, op)
		}
		if op.Id == opA.Id {
			sawOpA = true
		}
	}
	if !sawOpA {
		t.Fatalf("expected opA (%d) in GetOperations(pending-a), got %+v", opA.Id, gotA.Msg.Operations)
	}

	// ClearHistory(OnlyFailed) with OpSelector.RepoId deletes only pending-a's failed op.
	if _, err := sut.handler.ClearHistory(ctx, connect.NewRequest(&v1.ClearHistoryRequest{
		Selector: &v1.OpSelector{
			InstanceId: proto.String("iso-inst"),
			RepoGuid:   proto.String(""),
			RepoId:     proto.String("pending-a"),
		},
		OnlyFailed: true,
	})); err != nil {
		t.Fatalf("ClearHistory(pending-a): %v", err)
	}
	if _, err := sut.oplog.Get(opA.Id); !errors.Is(err, oplog.ErrNotExist) {
		t.Fatalf("expected opA deleted by ClearHistory, got err=%v", err)
	}
	if _, err := sut.oplog.Get(opB.Id); err != nil {
		t.Fatalf("expected opB preserved after ClearHistory(pending-a), got err=%v", err)
	}

	// RemoveRepo deletes all of pending-b's empty-GUID ops via SetRepoID.
	if _, err := sut.handler.RemoveRepo(ctx, connect.NewRequest(&v1.RemoveRepoRequest{RepoId: "pending-b"})); err != nil {
		t.Fatalf("RemoveRepo(pending-b): %v", err)
	}
	gotB, err := sut.handler.GetOperations(ctx, connect.NewRequest(&v1.GetOperationsRequest{
		Selector: &v1.OpSelector{
			InstanceId: proto.String("iso-inst"),
			RepoGuid:   proto.String(""),
			RepoId:     proto.String("pending-b"),
		},
	}))
	if err != nil {
		t.Fatalf("GetOperations(pending-b after remove): %v", err)
	}
	if len(gotB.Msg.Operations) != 0 {
		t.Fatalf("expected all pending-b ops deleted by RemoveRepo, got %+v", gotB.Msg.Operations)
	}

	// Verify GetSummaryDashboard still works cleanly with empty/remaining config.
	if _, err := sut.uiHandler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{})); err != nil {
		t.Fatalf("GetSummaryDashboard: %v", err)
	}
}
