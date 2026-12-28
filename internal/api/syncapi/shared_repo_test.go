package syncapi

import (
	"context"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/internal/api/syncapi/permissions"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"go.uber.org/zap"
)

func newSharedRepoTestHandler(t *testing.T, peerInstanceID string, perms []*v1.Multihost_Permission) (*syncSessionHandlerClient, *config.ConfigManager) {
	t.Helper()
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: "client-instance",
				Multihost: &v1.Multihost{
					Identity: clientKey,
					KnownHosts: []*v1.Multihost_Peer{
						{
							InstanceId:  peerInstanceID,
							Keyid:       "peer-key",
							InstanceUrl: "http://127.0.0.1:9898",
						},
					},
				},
			},
		},
	}
	permSet, err := permissions.NewPermissionSet(perms)
	if err != nil {
		t.Fatal(err)
	}
	h := &syncSessionHandlerClient{
		mgr:         &SyncManager{configMgr: cfgMgr},
		peer:        &v1.Multihost_Peer{InstanceId: peerInstanceID, Keyid: "peer-key"},
		permissions: permSet,
		l:           zap.NewNop(),
	}
	return h, cfgMgr
}

func TestHandleSetConfig_SharedRepoSanitization(t *testing.T) {
	t.Parallel()
	validGUID := strings.Repeat("a", 64)
	recvOnly := []*v1.Multihost_Permission{
		{Type: v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS},
	}

	t.Run("strips active fields and pins origin for receive-only peer", func(t *testing.T) {
		t.Parallel()
		h, cfgMgr := newSharedRepoTestHandler(t, "trusted-hub", recvOnly)
		in := &v1.Repo{
			Id:               "shared-s3",
			Guid:             validGUID,
			Uri:              "s3:https://s3.example.com/bucket",
			Password:         "repo-pass",
			Env:              []string{"AWS_ACCESS_KEY_ID=ak", "AWS_SECRET_ACCESS_KEY=sk"},
			Flags:            []string{"--no-cache", "--compression=max", "-o s3.connections=4"},
			Engine:           v1.Repo_ENGINE_RESTIC,
			OriginInstanceId: "",
			AutoInitialize:   true,
			AutoUnlock:       true,
			CommandPrefix:    &v1.CommandPrefix{CpuNice: v1.CommandPrefix_CPU_LOW},
			PrunePolicy:      &v1.PrunePolicy{Schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "* * * * *"}}},
			CheckPolicy:      &v1.CheckPolicy{Schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "* * * * *"}}},
			ForgetPolicy:     &v1.ForgetPolicy{Schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "* * * * *"}}},
			Hooks: []*v1.Hook{
				{
					Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
					Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
				},
			},
		}
		if err := h.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{Repos: []*v1.Repo{in}}); err != nil {
			t.Fatalf("HandleSetConfig: %v", err)
		}
		cfg, err := cfgMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		got := config.FindRepo(cfg, "shared-s3")
		if got == nil {
			t.Fatal("expected sanitized shared repo to be persisted")
		}
		if got.GetOriginInstanceId() != "trusted-hub" {
			t.Fatalf("OriginInstanceId = %q, want trusted-hub", got.GetOriginInstanceId())
		}
		if !got.GetShared() {
			t.Fatal("expected Shared to be true")
		}
		if len(got.GetHooks()) != 0 || got.GetPrunePolicy() != nil || got.GetCheckPolicy() != nil || got.GetForgetPolicy() != nil {
			t.Fatalf("expected hooks and maintenance policies omitted, got %+v", got)
		}
		if got.GetAutoInitialize() || got.GetAutoUnlock() || got.GetCommandPrefix() != nil {
			t.Fatalf("expected autoInit/autoUnlock/commandPrefix omitted, got %+v", got)
		}
		if len(got.GetEnv()) != 2 || len(got.GetFlags()) != 3 {
			t.Fatalf("expected safe env/flags preserved, got env=%v flags=%v", got.GetEnv(), got.GetFlags())
		}
	})

	t.Run("rejects unsafe shared repo payloads", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			repo *v1.Repo
		}{
			{
				name: "empty guid",
				repo: &v1.Repo{Id: "r", Uri: "s3:https://s3.example.com/b"},
			},
			{
				name: "non-hex guid",
				repo: &v1.Repo{Id: "r", Guid: strings.Repeat("z", 64), Uri: "s3:https://s3.example.com/b"},
			},
			{
				name: "secret ref in password",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Password: "${file:/etc/passwd}"},
			},
			{
				name: "secret ref in uri",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "${SECRET_URI}"},
			},
			{
				name: "secret ref in env",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Env: []string{"AWS_SECRET_ACCESS_KEY=${file:/tmp/secret}"}},
			},
			{
				name: "secret ref in flags",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Flags: []string{"--compression=${COMP}"}},
			},
			{
				name: "RESTIC_PASSWORD_COMMAND env",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Env: []string{"RESTIC_PASSWORD_COMMAND=id"}},
			},
			{
				name: "LD_PRELOAD env",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Env: []string{"LD_PRELOAD=/tmp/evil.so"}},
			},
			{
				name: "OPENDAL_ROOT env",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Env: []string{"OPENDAL_ROOT=/"}},
			},
			{
				name: "OPENDAL_EXEC env suffix",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Env: []string{"OPENDAL_HELPER_EXEC=/bin/sh"}},
			},
			{
				name: "password-command flag",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Flags: []string{"--password-command=id"}},
			},
			{
				name: "sftp option flag",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Flags: []string{"-o sftp.command=id"}},
			},
			{
				name: "attached rclone option flag",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Flags: []string{"-orclone.program=sh"}},
			},
			{
				name: "flag-like value for value flag",
				repo: &v1.Repo{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b", Flags: []string{"--compression --password-command=id"}},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h, _ := newSharedRepoTestHandler(t, "trusted-hub", recvOnly)
				err := h.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{Repos: []*v1.Repo{tc.repo}})
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
			})
		}
	})

	t.Run("rejects empty authenticated peer instance id", func(t *testing.T) {
		t.Parallel()
		h, _ := newSharedRepoTestHandler(t, "", recvOnly)
		err := h.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{
			Repos: []*v1.Repo{{Id: "r", Guid: validGUID, Uri: "s3:https://s3.example.com/b"}},
		})
		if err == nil {
			t.Fatal("expected error for empty peer instance ID")
		}
	})

	t.Run("preserves full repo for READ_WRITE_CONFIG peer", func(t *testing.T) {
		t.Parallel()
		rw := []*v1.Multihost_Permission{
			{Type: v1.Multihost_Permission_PERMISSION_READ_WRITE_CONFIG, Scopes: []string{"*"}},
		}
		h, cfgMgr := newSharedRepoTestHandler(t, "admin-hub", rw)
		in := &v1.Repo{
			Id:       "managed",
			Guid:     validGUID,
			Uri:      "s3:https://s3.example.com/managed",
			Password: "pw",
			Hooks: []*v1.Hook{
				{
					Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
					Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo ok"}},
				},
			},
		}
		if err := h.HandleSetConfig(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionSetConfig{Repos: []*v1.Repo{in}}); err != nil {
			t.Fatalf("HandleSetConfig: %v", err)
		}
		cfg, _ := cfgMgr.Get()
		got := config.FindRepo(cfg, "managed")
		if got == nil || len(got.GetHooks()) != 1 {
			t.Fatalf("expected READ_WRITE_CONFIG repo hooks preserved, got %+v", got)
		}
	})
}

func TestSendSharedReposToClient_SanitizesAndSkipsIncomplete(t *testing.T) {
	t.Parallel()
	validGUID := strings.Repeat("b", 64)
	perms, err := permissions.NewPermissionSet([]*v1.Multihost_Permission{
		{Type: v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS, Scopes: []string{"*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &syncSessionHandlerServer{permissions: perms}

	t.Run("skips all when server instance ID is empty", func(t *testing.T) {
		t.Parallel()
		stream := newBidiSyncCommandStream()
		cfg := &v1.Config{
			Instance: "",
			Repos:    []*v1.Repo{{Id: "r1", Guid: validGUID, Shared: true}},
		}
		if n := h.sendSharedReposToClient(stream, cfg); n != 0 {
			t.Fatalf("got %d repos sent, want 0", n)
		}
	})

	t.Run("skips empty GUID and strips active fields", func(t *testing.T) {
		t.Parallel()
		stream := newBidiSyncCommandStream()
		cfg := &v1.Config{
			Instance: "hub-1",
			Repos: []*v1.Repo{
				{Id: "pending", Guid: "", Shared: true},
				{
					Id:             "ready",
					Guid:           validGUID,
					Uri:            "s3:https://s3.example.com/ready",
					Shared:         true,
					AutoUnlock:     true,
					AutoInitialize: true,
					CommandPrefix:  &v1.CommandPrefix{CpuNice: v1.CommandPrefix_CPU_LOW},
					PrunePolicy:    &v1.PrunePolicy{},
					CheckPolicy:    &v1.CheckPolicy{},
					ForgetPolicy:   &v1.ForgetPolicy{},
					Hooks: []*v1.Hook{
						{
							Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START},
							Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "id"}},
						},
					},
				},
			},
		}
		if n := h.sendSharedReposToClient(stream, cfg); n != 1 {
			t.Fatalf("got %d repos sent, want 1", n)
		}
		item := <-stream.sendChan
		repos := item.GetSetConfig().GetRepos()
		if len(repos) != 1 {
			t.Fatalf("expected 1 pushed repo, got %d", len(repos))
		}
		r := repos[0]
		if r.GetOriginInstanceId() != "hub-1" || r.GetId() != "ready" {
			t.Fatalf("unexpected pushed repo: %+v", r)
		}
		if len(r.GetHooks()) != 0 || r.GetPrunePolicy() != nil || r.GetCheckPolicy() != nil || r.GetForgetPolicy() != nil || r.GetAutoUnlock() || r.GetAutoInitialize() || r.GetCommandPrefix() != nil {
			t.Fatalf("expected active fields stripped from pushed repo, got %+v", r)
		}
		if len(cfg.Repos[1].GetHooks()) != 1 {
			t.Fatalf("expected original config repo unmodified, got %+v", cfg.Repos[1])
		}
	})
}
