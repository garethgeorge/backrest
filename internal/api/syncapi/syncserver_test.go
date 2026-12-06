package syncapi

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/gen/go/v1sync/v1syncconnect"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/testutil"
	"go.uber.org/zap"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/protobuf/proto"
)

func newTestOpLog(t *testing.T) *oplog.OpLog {
	t.Helper()
	store, err := sqlitestore.NewMemorySqliteStore(t)
	if err != nil {
		t.Fatalf("NewMemorySqliteStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	log, err := oplog.NewOpLog(store)
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	return log
}

func newTestSyncServerHandler(t *testing.T, peerKeyID string) (*syncSessionHandlerServer, *oplog.OpLog, *remoteOpIDMapper) {
	t.Helper()
	log := newTestOpLog(t)
	mapper, err := newRemoteOpIDMapper(log, 64)
	if err != nil {
		t.Fatalf("newRemoteOpIDMapper: %v", err)
	}
	h := &syncSessionHandlerServer{
		mgr: &SyncManager{
			oplog: log,
		},
		peer: &v1.Multihost_Peer{
			InstanceId: defaultClientID,
			Keyid:      peerKeyID,
		},
		mapper: mapper,
		l:      zap.NewNop(),
	}
	return h, log, mapper
}

func makeRemoteOp(id, flowID, modno int64, msg string) *v1.Operation {
	now := time.Now().UnixMilli()
	return &v1.Operation{
		Id:              id,
		FlowId:          flowID,
		Modno:           modno,
		InstanceId:      defaultClientID,
		RepoId:          defaultRepoID,
		RepoGuid:        defaultRepoGUID,
		PlanId:          defaultPlanID,
		UnixTimeStartMs: now - 1000,
		UnixTimeEndMs:   now,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		DisplayMessage:  msg,
		Op: &v1.Operation_OperationIndexSnapshot{
			OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{
					Id:         "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
					UnixTimeMs: now - 1000,
				},
			},
		},
	}
}

func receiveOps(t *testing.T, h *syncSessionHandlerServer, ev *v1.OperationEvent) error {
	t.Helper()
	return h.HandleReceiveOperations(context.Background(), nil, &v1sync.SyncStreamItem_SyncActionReceiveOperations{
		Event: ev,
	})
}

func TestRemoteOpIDMapper_SetAndEvict(t *testing.T) {
	testutil.InstallZapLogger(t)
	log := newTestOpLog(t)
	mapper, err := newRemoteOpIDMapper(log, 16)
	if err != nil {
		t.Fatalf("newRemoteOpIDMapper: %v", err)
	}

	// Populate cache directly without DB entries to verify cache-level behavior.
	mapper.Set("peer-a", 10, 100, 20, 200)
	mapper.Set("peer-b", 10, 300, 20, 400)
	// Zero IDs must be ignored.
	mapper.Set("peer-a", 0, 999, 0, 999)
	mapper.Set("peer-a", 50, 0, 60, 0)

	opID, flowID, err := mapper.TranslateOpIdAndFlowID("peer-a", 10, 20)
	if err != nil {
		t.Fatalf("TranslateOpIdAndFlowID(peer-a): %v", err)
	}
	if opID != 100 || flowID != 200 {
		t.Fatalf("got (%d, %d), want (100, 200)", opID, flowID)
	}

	opIDB, flowIDB, err := mapper.TranslateOpIdAndFlowID("peer-b", 10, 20)
	if err != nil {
		t.Fatalf("TranslateOpIdAndFlowID(peer-b): %v", err)
	}
	if opIDB != 300 || flowIDB != 400 {
		t.Fatalf("got (%d, %d), want (300, 400)", opIDB, flowIDB)
	}

	// Evicting only opID preserves flowID and other peer's entries.
	mapper.Evict("peer-a", 10, 0)
	opID, flowID, err = mapper.TranslateOpIdAndFlowID("peer-a", 10, 20)
	if err != nil {
		t.Fatalf("TranslateOpIdAndFlowID after opID evict: %v", err)
	}
	if opID != 0 || flowID != 200 {
		t.Fatalf("got (%d, %d), want (0, 200)", opID, flowID)
	}

	// Evicting flowID clears flowID too; peer-b remains intact.
	mapper.Evict("peer-a", 0, 20)
	opID, flowID, err = mapper.TranslateOpIdAndFlowID("peer-a", 10, 20)
	if err != nil {
		t.Fatalf("TranslateOpIdAndFlowID after flowID evict: %v", err)
	}
	if opID != 0 || flowID != 0 {
		t.Fatalf("got (%d, %d), want (0, 0)", opID, flowID)
	}

	opIDB, flowIDB, err = mapper.TranslateOpIdAndFlowID("peer-b", 10, 20)
	if err != nil {
		t.Fatalf("TranslateOpIdAndFlowID(peer-b) after peer-a evict: %v", err)
	}
	if opIDB != 300 || flowIDB != 400 {
		t.Fatalf("got (%d, %d), want (300, 400)", opIDB, flowIDB)
	}
}

func TestSyncServer_InsertOrUpdate_StaleMappingReinserts(t *testing.T) {
	testutil.InstallZapLogger(t)

	t.Run("single op in flow deleted locally", func(t *testing.T) {
		h, log, mapper := newTestSyncServerHandler(t, "peer-key-1")

		// Client creates op 42 (flow 42) and syncs it to host.
		clientOp := makeRemoteOp(42, 42, 10, "initial")
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_CreatedOperations{
				CreatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(clientOp).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("CreatedOperations failed: %v", err)
		}

		// Also send an update so both insert and update paths have cached the mapping.
		clientOp.Modno = 11
		clientOp.DisplayMessage = "updated-before-gc"
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_UpdatedOperations{
				UpdatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(clientOp).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("initial UpdatedOperations failed: %v", err)
		}

		ops := getOperations(t, log, oplog.Query{})
		if len(ops) != 1 {
			t.Fatalf("expected 1 op on host, got %d", len(ops))
		}
		firstLocalID := ops[0].Id

		// Host locally deletes the operation (simulating GC / ClearHistory), bypassing mapper.
		if err := log.Delete(firstLocalID); err != nil {
			t.Fatalf("host Delete: %v", err)
		}

		// Confirm mapper still holds the stale cached mapping.
		cachedID, _, err := mapper.TranslateOpIdAndFlowID("peer-key-1", 42, 42)
		if err != nil {
			t.Fatalf("TranslateOpIdAndFlowID: %v", err)
		}
		if cachedID != firstLocalID {
			t.Fatalf("expected stale cached ID %d, got %d", firstLocalID, cachedID)
		}

		// Client updates the operation (e.g. forgot: true). Must evict & re-insert cleanly.
		clientOp.Modno = 12
		clientOp.DisplayMessage = "forgot-after-gc"
		clientOp.GetOperationIndexSnapshot().Forgot = true
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_UpdatedOperations{
				UpdatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(clientOp).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("UpdatedOperations after local delete failed: %v", err)
		}

		ops = getOperations(t, log, oplog.Query{})
		if len(ops) != 1 {
			t.Fatalf("expected 1 op after re-insert, got %d", len(ops))
		}
		secondLocalID := ops[0].Id
		if secondLocalID == firstLocalID || secondLocalID == 0 {
			t.Fatalf("expected new local ID != %d, got %d", firstLocalID, secondLocalID)
		}
		if ops[0].FlowId != secondLocalID {
			t.Fatalf("expected fresh FlowId == %d when entire flow was deleted, got %d", secondLocalID, ops[0].FlowId)
		}
		if ops[0].Modno != 12 {
			t.Fatalf("expected preserved Modno 12, got %d", ops[0].Modno)
		}
		if !ops[0].GetOperationIndexSnapshot().GetForgot() {
			t.Fatalf("expected Forgot=true after update")
		}

		// A subsequent update must use the newly cached ID and update in-place without duplicates.
		clientOp.Modno = 13
		clientOp.DisplayMessage = "updated-again"
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_UpdatedOperations{
				UpdatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(clientOp).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("second UpdatedOperations failed: %v", err)
		}

		ops = getOperations(t, log, oplog.Query{})
		if len(ops) != 1 {
			t.Fatalf("expected 1 op after second update, got %d", len(ops))
		}
		if ops[0].Id != secondLocalID || ops[0].DisplayMessage != "updated-again" || ops[0].Modno != 13 {
			t.Fatalf("unexpected op state after second update: %+v", ops[0])
		}
	})

	t.Run("one op in multi-op flow deleted locally preserves sibling flow ID", func(t *testing.T) {
		h, log, _ := newTestSyncServerHandler(t, "peer-key-1")

		op1 := makeRemoteOp(1, 1, 1, "flow-op1")
		op2 := makeRemoteOp(2, 1, 2, "flow-op2")
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_CreatedOperations{
				CreatedOperations: &v1.OperationList{Operations: []*v1.Operation{
					proto.Clone(op1).(*v1.Operation),
					proto.Clone(op2).(*v1.Operation),
				}},
			},
		}); err != nil {
			t.Fatalf("CreatedOperations failed: %v", err)
		}

		ops := getOperations(t, log, oplog.Query{})
		if len(ops) != 2 {
			t.Fatalf("expected 2 ops, got %d", len(ops))
		}
		var localOp1ID, siblingFlowID int64
		for _, op := range ops {
			if op.OriginalId == 1 {
				localOp1ID = op.Id
			} else if op.OriginalId == 2 {
				siblingFlowID = op.FlowId
			}
		}

		// Delete only op1 locally, leaving sibling op2 in the flow.
		if err := log.Delete(localOp1ID); err != nil {
			t.Fatalf("Delete(localOp1ID): %v", err)
		}

		op1.Modno = 3
		op1.DisplayMessage = "flow-op1-updated"
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_UpdatedOperations{
				UpdatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(op1).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("UpdatedOperations for op1 failed: %v", err)
		}

		ops = getOperations(t, log, oplog.Query{})
		if len(ops) != 2 {
			t.Fatalf("expected 2 ops, got %d", len(ops))
		}
		for _, op := range ops {
			if op.FlowId != siblingFlowID {
				t.Fatalf("expected op original_id=%d to preserve sibling FlowId=%d, got %d", op.OriginalId, siblingFlowID, op.FlowId)
			}
		}
	})
}

func TestSyncServer_DeleteNonExistentOperation(t *testing.T) {
	testutil.InstallZapLogger(t)

	t.Run("never existed", func(t *testing.T) {
		h, _, _ := newTestSyncServerHandler(t, "peer-key-1")
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_DeletedOperations{
				DeletedOperations: &types.Int64List{Values: []int64{999}},
			},
		}); err != nil {
			t.Fatalf("expected nil error deleting non-existent op, got: %v", err)
		}
	})

	t.Run("deleted locally while cached in mapper", func(t *testing.T) {
		h, log, mapper := newTestSyncServerHandler(t, "peer-key-1")

		op := makeRemoteOp(50, 50, 5, "will-be-deleted")
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_CreatedOperations{
				CreatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(op).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("CreatedOperations: %v", err)
		}

		ops := getOperations(t, log, oplog.Query{})
		if len(ops) != 1 {
			t.Fatalf("expected 1 op, got %d", len(ops))
		}
		if err := log.Delete(ops[0].Id); err != nil {
			t.Fatalf("host Delete: %v", err)
		}

		// Client deletes op 50 after host already deleted it.
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_DeletedOperations{
				DeletedOperations: &types.Int64List{Values: []int64{50}},
			},
		}); err != nil {
			t.Fatalf("expected nil error on delete of already-deleted op, got: %v", err)
		}

		// Stale entry must also be evicted from mapper.
		cachedID, _, err := mapper.TranslateOpIdAndFlowID("peer-key-1", 50, 50)
		if err != nil {
			t.Fatalf("TranslateOpIdAndFlowID: %v", err)
		}
		if cachedID != 0 {
			t.Fatalf("expected stale mapping to be evicted, got local ID %d", cachedID)
		}
	})

	t.Run("cleans up duplicate local rows for original_id", func(t *testing.T) {
		h, log, mapper := newTestSyncServerHandler(t, "peer-key-1")

		for i := 0; i < 2; i++ {
			dup := makeRemoteOp(0, 0, 0, "dup")
			dup.OriginalInstanceKeyid = "peer-key-1"
			dup.OriginalId = 77
			dup.OriginalFlowId = 77
			if err := log.Add(dup); err != nil {
				t.Fatalf("Add dup %d: %v", i, err)
			}
		}
		mapper.Set("peer-key-1", 77, 1, 77, 1)

		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_DeletedOperations{
				DeletedOperations: &types.Int64List{Values: []int64{77}},
			},
		}); err != nil {
			t.Fatalf("DeletedOperations with duplicates failed: %v", err)
		}

		if ops := getOperations(t, log, oplog.Query{}); len(ops) != 0 {
			t.Fatalf("expected all duplicates deleted, found %d", len(ops))
		}
	})
}

func TestSyncServer_HandleOperationManifest_EvictsDeletedMappings(t *testing.T) {
	testutil.InstallZapLogger(t)
	h, log, mapper := newTestSyncServerHandler(t, "peer-key-1")

	op := makeRemoteOp(10, 10, 1, "manifest-op")
	if err := receiveOps(t, h, &v1.OperationEvent{
		Event: &v1.OperationEvent_CreatedOperations{
			CreatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(op).(*v1.Operation)}},
		},
	}); err != nil {
		t.Fatalf("CreatedOperations: %v", err)
	}

	stream := newBidiSyncCommandStream()
	if err := h.HandleOperationManifest(context.Background(), stream, &v1sync.SyncStreamItem_SyncActionOperationManifest{
		OpIds:  []int64{},
		Modnos: []int64{},
	}); err != nil {
		t.Fatalf("HandleOperationManifest: %v", err)
	}

	if ops := getOperations(t, log, oplog.Query{}); len(ops) != 0 {
		t.Fatalf("expected 0 ops after empty manifest, got %d", len(ops))
	}
	cachedOpID, cachedFlowID, err := mapper.TranslateOpIdAndFlowID("peer-key-1", 10, 10)
	if err != nil {
		t.Fatalf("TranslateOpIdAndFlowID: %v", err)
	}
	if cachedOpID != 0 || cachedFlowID != 0 {
		t.Fatalf("expected evicted mappings (0, 0), got (%d, %d)", cachedOpID, cachedFlowID)
	}
}

func TestSyncServer_InvalidPermissionLeavesPeerUnsetAndDisconnectNoop(t *testing.T) {
	testutil.InstallZapLogger(t)

	psm := NewInMemoryPeerStateManager()
	mgr := &SyncManager{
		connectedPeers:   make(map[string]*connectedPeerHandle),
		serverPeerSeq:    make(map[string]uint64),
		peerStateManager: psm,
	}

	const peerKey = "ed25519.bad-perm-peer"
	connectedState := newPeerState(defaultClientID, peerKey)
	connectedState.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_CONNECTED
	connectedState.ConnectionStateMessage = "connected"
	psm.SetPeerState(peerKey, connectedState)

	badPeer := &v1.Multihost_Peer{
		InstanceId: defaultClientID,
		Keyid:      peerKey,
		Permissions: []*v1.Multihost_Permission{
			{
				Type:   v1.Multihost_Permission_PERMISSION_READ_CONFIG,
				Scopes: []string{"invalid-scope"},
			},
		},
	}

	snapshot := &syncConfigSnapshot{
		config: &v1.Config{
			Instance: defaultHostID,
			Multihost: &v1.Multihost{
				AuthorizedClients: []*v1.Multihost_Peer{badPeer},
			},
		},
	}

	h := newSyncHandlerServer(mgr, snapshot, nil)
	err := h.OnConnectionEstablished(context.Background(), newBidiSyncCommandStream(), badPeer)
	if err == nil {
		t.Fatal("expected error for invalid permission scope, got nil")
	}
	if h.peer != nil {
		t.Fatalf("expected h.peer to remain nil on permission validation failure, got %+v", h.peer)
	}
	if h.handle != nil {
		t.Fatalf("expected h.handle to remain nil on permission validation failure")
	}

	// Even if disconnectServerPeer is called with a nil handle directly, it must not clobber PeerState.
	mgr.disconnectServerPeer(peerKey, nil, func() *PeerState {
		st := newPeerState(defaultClientID, peerKey)
		st.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
		return st
	})
	if st := psm.GetPeerState(peerKey); st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
		t.Fatalf("expected PeerState to remain CONNECTED, got %+v", st)
	}
}

func TestSyncManager_InvalidPrivateKeyClearsSnapshot(t *testing.T) {
	testutil.InstallZapLogger(t)

	goodKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: defaultHostID,
				Multihost: &v1.Multihost{
					Identity: goodKey,
				},
			},
		},
	}

	mgr := NewSyncManager(cfgMgr, nil, nil, NewInMemoryPeerStateManager())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.RunSync(ctx)
	}()

	testutil.Try(t, ctx, func() error {
		if mgr.getSyncConfigSnapshot() == nil {
			return context.DeadlineExceeded
		}
		return nil
	})

	// Clearing multihost config via ConfigManager triggers RunSync to clear snapshot.
	if err := cfgMgr.Update(&v1.Config{
		Version:  migrations.CurrentVersion,
		Modno:    1,
		Instance: defaultHostID,
	}); err != nil {
		t.Fatalf("ConfigManager.Update(no multihost): %v", err)
	}
	testutil.Try(t, ctx, func() error {
		if mgr.getSyncConfigSnapshot() != nil {
			return context.DeadlineExceeded
		}
		return nil
	})

	// Restore valid snapshot via RunSync.
	if err := cfgMgr.Update(&v1.Config{
		Version:  migrations.CurrentVersion,
		Modno:    2,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: goodKey,
		},
	}); err != nil {
		t.Fatalf("ConfigManager.Update(goodKey): %v", err)
	}
	testutil.Try(t, ctx, func() error {
		if mgr.getSyncConfigSnapshot() == nil {
			return context.DeadlineExceeded
		}
		return nil
	})

	cancel()
	<-done

	// Verify setSyncConfigSnapshot clears an existing snapshot on invalid private key.
	badCfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Modno:    3,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: &v1.PrivateKey{
				Keyid:       goodKey.Keyid,
				Ed25519Priv: "corrupt",
				Ed25519Pub:  goodKey.Ed25519Pub,
			},
		},
	}
	if _, ok := mgr.setSyncConfigSnapshot(badCfg); ok {
		t.Fatal("expected setSyncConfigSnapshot to fail for invalid private key")
	}
	if mgr.getSyncConfigSnapshot() != nil {
		t.Fatal("expected snapshot to be cleared after NewPrivateKey failure")
	}
}

func TestSyncServer_StaleSnapshotDoesNotBypassDeleteAndRepair(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	repairSecret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatal(err)
	}

	initialHostCfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: hostKey,
			AuthorizedClients: []*v1.Multihost_Peer{
				{Keyid: clientKey.Keyid, InstanceId: defaultClientID},
			},
		},
	}
	peerHost := newPeerUnderTest(t, initialHostCfg)
	// Populate a snapshot containing clientKey, and deliberately do NOT run
	// peerHost.manager.RunSync so snapshot remains stale after configMgr updates.
	if _, ok := peerHost.manager.setSyncConfigSnapshot(initialHostCfg); !ok {
		t.Fatal("setSyncConfigSnapshot failed")
	}
	hostAddr := startH2CSyncServerOnly(t, peerHost)

	// Remove the authorized client in configMgr while snapshot still holds it.
	if err := peerHost.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.AuthorizedClients = nil
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("remove authorized client: %v", err)
	}

	// Client without pairing token must be rejected (must not authorize via stale snapshot).
	unpairedClient := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       hostKey.Keyid,
					InstanceId:  defaultHostID,
					InstanceUrl: fmt.Sprintf("http://%s", hostAddr),
				},
			},
		},
	})
	unpairedCtx, cancelUnpaired := context.WithCancel(ctx)
	var unpairedWg sync.WaitGroup
	unpairedWg.Add(1)
	go func() {
		defer unpairedWg.Done()
		unpairedClient.manager.RunSync(unpairedCtx)
	}()
	waitForConnectionState(t, ctx, unpairedClient, &v1.Multihost_Peer{
		Keyid:      hostKey.Keyid,
		InstanceId: defaultHostID,
	}, v1sync.ConnectionState_CONNECTION_STATE_ERROR_AUTH)
	cancelUnpaired()
	unpairedWg.Wait()

	// Add a pairing token and reconnect with it; server must run pairing against live configMgr.
	if err := peerHost.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.PairingTokens = []*v1.Multihost_PairingToken{
			{
				Secret:        repairSecret,
				Label:         "repair-token",
				CreatedAtUnix: time.Now().Unix(),
				ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
				MaxUses:       1,
			},
		}
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("add pairing token: %v", err)
	}

	repairedClient := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                hostKey.Keyid,
					InstanceId:           defaultHostID,
					InstanceUrl:          fmt.Sprintf("http://%s", hostAddr),
					InitialPairingSecret: repairSecret,
				},
			},
		},
	})
	repairedCtx, cancelRepaired := context.WithCancel(ctx)
	var repairedWg sync.WaitGroup
	repairedWg.Add(1)
	go func() {
		defer repairedWg.Done()
		repairedClient.manager.RunSync(repairedCtx)
	}()
	defer func() {
		cancelRepaired()
		repairedWg.Wait()
	}()

	tryConnect(t, ctx, repairedClient, &v1.Multihost_Peer{
		Keyid:      hostKey.Keyid,
		InstanceId: defaultHostID,
	})
	testutil.Try(t, ctx, func() error {
		cfg, err := peerHost.configMgr.Get()
		if err != nil {
			return err
		}
		if len(cfg.GetMultihost().GetAuthorizedClients()) != 1 || len(cfg.GetMultihost().GetPairingTokens()) != 0 {
			return fmt.Errorf("expected re-paired client in configMgr and token consumed, got clients=%d tokens=%d",
				len(cfg.GetMultihost().GetAuthorizedClients()), len(cfg.GetMultihost().GetPairingTokens()))
		}
		return nil
	})
}

func TestSyncManager_RapidDeleteAndReaddDoesNotDropConfigChange(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	repairSecret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatal(err)
	}

	peerHost := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: hostKey,
			AuthorizedClients: []*v1.Multihost_Peer{
				{Keyid: clientKey.Keyid, InstanceId: defaultClientID},
			},
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        repairSecret,
					Label:         "rapid-repair",
					CreatedAtUnix: time.Now().Unix(),
					ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
					MaxUses:       1,
				},
			},
		},
	})
	hostAddr := startH2CSyncServerOnly(t, peerHost)

	knownHost := &v1.Multihost_Peer{
		Keyid:       hostKey.Keyid,
		InstanceId:  defaultHostID,
		InstanceUrl: fmt.Sprintf("http://%s", hostAddr),
	}
	peerClient := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Multihost: &v1.Multihost{
			Identity:   clientKey,
			KnownHosts: []*v1.Multihost_Peer{proto.Clone(knownHost).(*v1.Multihost_Peer)},
		},
	})

	syncCtx, cancelSync := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); peerHost.manager.RunSync(syncCtx) }()
	go func() { defer wg.Done(); peerClient.manager.RunSync(syncCtx) }()
	defer func() {
		cancelSync()
		wg.Wait()
	}()

	tryConnect(t, ctx, peerClient, knownHost)

	// Perform a rapid back-to-back delete + re-add while RunSync is busy in stopSync().
	if err := peerClient.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.KnownHosts = nil
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("delete known host: %v", err)
	}
	if err := peerClient.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		kh := proto.Clone(knownHost).(*v1.Multihost_Peer)
		kh.InitialPairingSecret = repairSecret
		cfg.Multihost.KnownHosts = []*v1.Multihost_Peer{kh}
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("re-add known host: %v", err)
	}

	testutil.Try(t, ctx, func() error {
		clients := peerClient.manager.GetSyncClients()
		if len(clients) != 1 || clients[hostKey.Keyid] == nil {
			return fmt.Errorf("expected SyncClient to be running after rapid delete+readd, got %d clients", len(clients))
		}
		st := peerClient.manager.peerStateManager.GetPeerState(hostKey.Keyid)
		if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
			return fmt.Errorf("waiting for CONNECTED state after rapid delete+readd, got %+v", st)
		}
		return nil
	})
}

func TestSyncStateHandler_SnapshotStreamCompletesCleanly(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey1, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey2, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}

	peerHost := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Multihost: &v1.Multihost{
			Identity: hostKey,
			AuthorizedClients: []*v1.Multihost_Peer{
				{Keyid: clientKey1.Keyid, InstanceId: "client-1"},
				{Keyid: clientKey2.Keyid, InstanceId: "client-2"},
			},
		},
	})
	st1 := newPeerState("client-1", clientKey1.Keyid)
	st1.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_CONNECTED
	st1.ConnectionStateMessage = "connected"
	peerHost.manager.peerStateManager.SetPeerState(clientKey1.Keyid, st1)

	st2 := newPeerState("client-2", clientKey2.Keyid)
	st2.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
	st2.ConnectionStateMessage = "disconnected"
	peerHost.manager.peerStateManager.SetPeerState(clientKey2.Keyid, st2)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle(v1syncconnect.NewBackrestSyncStateServiceHandler(NewBackrestSyncStateHandler(peerHost.manager)))
	srv := &http.Server{Handler: h2c.NewHandler(mux, &http2.Server{})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Shutdown(context.Background())

	httpClient := &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
		},
	}
	client := v1syncconnect.NewBackrestSyncStateServiceClient(httpClient, "http://"+ln.Addr().String())
	stream, err := client.GetPeerSyncStatesStream(ctx, connect.NewRequest(&v1sync.SyncStateStreamRequest{
		Subscribe: false,
	}))
	if err != nil {
		t.Fatalf("GetPeerSyncStatesStream: %v", err)
	}
	var got []string
	for stream.Receive() {
		got = append(got, stream.Msg().GetPeerKeyid())
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("expected nil stream error for Subscribe=false, got: %v", err)
	}
	_ = stream.Close()

	slices.Sort(got)
	want := []string{clientKey1.Keyid, clientKey2.Keyid}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got peer key IDs %v, want %v", got, want)
	}
}
