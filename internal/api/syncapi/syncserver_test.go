package syncapi

import (
	"context"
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
	"github.com/garethgeorge/backrest/internal/api/syncapi/permissions"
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
	snapID := fmt.Sprintf("%064x", id)
	return &v1.Operation{
		Id:              id,
		FlowId:          flowID,
		Modno:           modno,
		InstanceId:      defaultClientID,
		RepoId:          defaultRepoID,
		RepoGuid:        defaultRepoGUID,
		PlanId:          defaultPlanID,
		SnapshotId:      snapID,
		UnixTimeStartMs: now - 1000,
		UnixTimeEndMs:   now,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		DisplayMessage:  msg,
		Op: &v1.Operation_OperationIndexSnapshot{
			OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{
					Id:         snapID,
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
	oldClient := peerClient.manager.GetSyncClients()[hostKey.Keyid]
	if oldClient == nil {
		t.Fatal("expected initial SyncClient to be registered after tryConnect")
	}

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
		newClient := clients[hostKey.Keyid]
		if len(clients) != 1 || newClient == nil {
			return fmt.Errorf("expected SyncClient to be running after rapid delete+readd, got %d clients", len(clients))
		}
		if newClient == oldClient {
			return fmt.Errorf("expected SyncClient to be recreated after delete+readd, got same instance")
		}
		st := peerClient.manager.peerStateManager.GetPeerState(hostKey.Keyid)
		if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
			return fmt.Errorf("waiting for CONNECTED state after rapid delete+readd, got %+v", st)
		}
		clientCfg, err := peerClient.configMgr.Get()
		if err != nil {
			return err
		}
		if len(clientCfg.GetMultihost().GetKnownHosts()) != 1 || clientCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
			return fmt.Errorf("waiting for InitialPairingSecret to clear on client after rapid delete+readd")
		}
		return nil
	})
}

func TestSyncServer_HandleUnknownPeerPairing_Idempotent(t *testing.T) {
	testutil.InstallZapLogger(t)

	newHandshake := func(clientKey *v1.PrivateKey, instanceID, secret string) *v1sync.SyncStreamItem {
		return &v1sync.SyncStreamItem{
			Action: &v1sync.SyncStreamItem_Handshake{
				Handshake: &v1sync.SyncStreamItem_SyncActionHandshake{
					PublicKey: &v1.PublicKey{
						Keyid:      clientKey.Keyid,
						Ed25519Pub: clientKey.Ed25519Pub,
					},
					InstanceId:    instanceID,
					PairingSecret: secret,
				},
			},
		}
	}

	t.Run("concurrent calls with MaxUses 1 both succeed and increment Modno once", func(t *testing.T) {
		hostKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		clientKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		secret, err := cryptoutil.GeneratePairingSecret()
		if err != nil {
			t.Fatal(err)
		}

		peerHost := newPeerUnderTest(t, &v1.Config{
			Version:  migrations.CurrentVersion,
			Modno:    5,
			Instance: defaultHostID,
			Multihost: &v1.Multihost{
				Identity: hostKey,
				PairingTokens: []*v1.Multihost_PairingToken{
					{
						Secret:        secret,
						Label:         "max-uses-1",
						CreatedAtUnix: time.Now().Unix(),
						ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
						MaxUses:       1,
						Permissions: []*v1.Multihost_Permission{
							{Type: v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS},
						},
					},
				},
			},
		})
		initialCfg, err := peerHost.configMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		initialModno := initialCfg.GetModno()

		pairingFn := NewBackrestSyncHandler(peerHost.manager).handleUnknownPeerPairing()
		handshake := newHandshake(clientKey, defaultClientID, secret)

		start := make(chan struct{})
		results := make([]*v1.Multihost_Peer, 2)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		for i := range 2 {
			go func(idx int) {
				defer wg.Done()
				<-start
				results[idx], errs[idx] = pairingFn(handshake)
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("call %d failed unexpectedly: %v", i, err)
			}
			if results[i] == nil || results[i].GetKeyid() != clientKey.Keyid || results[i].GetInstanceId() != defaultClientID {
				t.Fatalf("call %d returned unexpected peer: %+v", i, results[i])
			}
		}
		if !proto.Equal(results[0], results[1]) {
			t.Fatalf("concurrent calls returned different peers: %+v vs %+v", results[0], results[1])
		}

		cfg, err := peerHost.configMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		if got := len(cfg.GetMultihost().GetAuthorizedClients()); got != 1 {
			t.Fatalf("expected 1 authorized client, got %d", got)
		}
		if got := len(cfg.GetMultihost().GetPairingTokens()); got != 0 {
			t.Fatalf("expected pairing token to be exhausted and removed once, got %d tokens", got)
		}
		if cfg.GetModno() != initialModno+1 {
			t.Fatalf("expected Modno=%d (single increment), got %d", initialModno+1, cfg.GetModno())
		}
	})

	t.Run("repeated call with MaxUses 2 consumes token once and avoids duplicate peer", func(t *testing.T) {
		hostKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		clientKey, err := cryptoutil.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		secret, err := cryptoutil.GeneratePairingSecret()
		if err != nil {
			t.Fatal(err)
		}

		peerHost := newPeerUnderTest(t, &v1.Config{
			Version:  migrations.CurrentVersion,
			Modno:    10,
			Instance: defaultHostID,
			Multihost: &v1.Multihost{
				Identity: hostKey,
				PairingTokens: []*v1.Multihost_PairingToken{
					{
						Secret:        secret,
						Label:         "max-uses-2",
						CreatedAtUnix: time.Now().Unix(),
						ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
						MaxUses:       2,
					},
				},
			},
		})
		initialCfg, err := peerHost.configMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		initialModno := initialCfg.GetModno()

		pairingFn := NewBackrestSyncHandler(peerHost.manager).handleUnknownPeerPairing()
		handshake := newHandshake(clientKey, defaultClientID, secret)

		p1, err := pairingFn(handshake)
		if err != nil {
			t.Fatalf("first pairing call failed: %v", err)
		}
		p2, err := pairingFn(handshake)
		if err != nil {
			t.Fatalf("second pairing call failed: %v", err)
		}
		if !proto.Equal(p1, p2) {
			t.Fatalf("repeated pairing call returned mismatched peer: %+v vs %+v", p1, p2)
		}

		cfg, err := peerHost.configMgr.Get()
		if err != nil {
			t.Fatal(err)
		}
		if got := len(cfg.GetMultihost().GetAuthorizedClients()); got != 1 {
			t.Fatalf("expected 1 authorized client, got %d", got)
		}
		if got := len(cfg.GetMultihost().GetPairingTokens()); got != 1 {
			t.Fatalf("expected 1 remaining pairing token, got %d", got)
		}
		if got := cfg.GetMultihost().GetPairingTokens()[0].GetUses(); got != 1 {
			t.Fatalf("expected token Uses=1 (consumed once), got %d", got)
		}
		if cfg.GetModno() != initialModno+1 {
			t.Fatalf("expected Modno=%d (single increment), got %d", initialModno+1, cfg.GetModno())
		}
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

	httpClient := newH2CClient()
	defer httpClient.CloseIdleConnections()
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

func TestSyncServer_IndexSnapshotDeduplication(t *testing.T) {
	testutil.InstallZapLogger(t)
	const snapID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	makeBackup := func(remoteID, remoteFlow, modno int64) *v1.Operation {
		now := time.Now().UnixMilli()
		return &v1.Operation{
			Id:              remoteID,
			FlowId:          remoteFlow,
			Modno:           modno,
			InstanceId:      defaultClientID,
			RepoId:          defaultRepoID,
			RepoGuid:        defaultRepoGUID,
			PlanId:          defaultPlanID,
			SnapshotId:      snapID,
			UnixTimeStartMs: now,
			UnixTimeEndMs:   now + 100,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}
	}
	makeIndex := func(remoteID, remoteFlow, modno int64, instID, msg string, forgot bool) *v1.Operation {
		now := time.Now().UnixMilli()
		return &v1.Operation{
			Id:              remoteID,
			FlowId:          remoteFlow,
			Modno:           modno,
			InstanceId:      instID,
			RepoId:          defaultRepoID,
			RepoGuid:        defaultRepoGUID,
			PlanId:          defaultPlanID,
			SnapshotId:      snapID,
			DisplayMessage:  msg,
			UnixTimeStartMs: now,
			UnixTimeEndMs:   now + 50,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Forgot:   forgot,
					Snapshot: &v1.ResticSnapshot{Id: snapID, UnixTimeMs: now},
				},
			},
		}
	}
	addHubStandaloneIndex := func(t *testing.T, log *oplog.OpLog, instID string) {
		t.Helper()
		op := makeIndex(0, 0, 0, instID, "hub-local-index", false)
		if err := log.Add(op); err != nil {
			t.Fatalf("log.Add hub index: %v", err)
		}
	}
	sendCreated := func(t *testing.T, h *syncSessionHandlerServer, op *v1.Operation) {
		t.Helper()
		if err := receiveOps(t, h, &v1.OperationEvent{
			Event: &v1.OperationEvent_CreatedOperations{
				CreatedOperations: &v1.OperationList{Operations: []*v1.Operation{proto.Clone(op).(*v1.Operation)}},
			},
		}); err != nil {
			t.Fatalf("receiveOps: %v", err)
		}
	}
	assertConverged := func(t *testing.T, log *oplog.OpLog) {
		t.Helper()
		ops := getOperations(t, log, oplog.Query{})
		var backups, indexes []*v1.Operation
		for _, op := range ops {
			if op.GetOperationBackup() != nil {
				backups = append(backups, op)
			}
			if op.GetOperationIndexSnapshot() != nil {
				indexes = append(indexes, op)
			}
		}
		if len(backups) != 1 || len(indexes) != 1 {
			t.Fatalf("expected 1 backup + 1 index op, got %d backups and %d indexes", len(backups), len(indexes))
		}
		if backups[0].FlowId != indexes[0].FlowId {
			t.Fatalf("expected backup (%d) and index (%d) in same FlowId", backups[0].FlowId, indexes[0].FlowId)
		}
		if indexes[0].OriginalInstanceKeyid != "peer-key-1" || indexes[0].OriginalId != 11 || indexes[0].OriginalFlowId != 10 {
			t.Fatalf("expected index op adopted by source spoke, got %+v", indexes[0])
		}
	}

	t.Run("spoke backup then spoke index", func(t *testing.T) {
		h, log, _ := newTestSyncServerHandler(t, "peer-key-1")
		sendCreated(t, h, makeBackup(10, 10, 1))
		sendCreated(t, h, makeIndex(11, 10, 2, defaultClientID, "spoke-index", false))
		assertConverged(t, log)
	})

	t.Run("spoke index then spoke backup", func(t *testing.T) {
		h, log, _ := newTestSyncServerHandler(t, "peer-key-1")
		sendCreated(t, h, makeIndex(11, 10, 1, defaultClientID, "spoke-index", false))
		sendCreated(t, h, makeBackup(10, 10, 2))
		assertConverged(t, log)
	})

	t.Run("hub local index then spoke backup then spoke index", func(t *testing.T) {
		h, log, _ := newTestSyncServerHandler(t, "peer-key-1")
		addHubStandaloneIndex(t, log, defaultClientID)
		sendCreated(t, h, makeBackup(10, 10, 1))
		sendCreated(t, h, makeIndex(11, 10, 2, defaultClientID, "spoke-index", false))
		assertConverged(t, log)
	})

	t.Run("hub local index then spoke index then spoke backup", func(t *testing.T) {
		h, log, _ := newTestSyncServerHandler(t, "peer-key-1")
		addHubStandaloneIndex(t, log, defaultClientID)
		sendCreated(t, h, makeIndex(11, 10, 1, defaultClientID, "spoke-index", false))
		sendCreated(t, h, makeBackup(10, 10, 2))
		assertConverged(t, log)
	})

	t.Run("non-source peer drops duplicate and does not overwrite hub or source", func(t *testing.T) {
		hNonSource, log, _ := newTestSyncServerHandler(t, "observer-key")
		addHubStandaloneIndex(t, log, defaultHostID)

		// observer-peer sends OperationIndexSnapshot belonging to defaultHostID.
		sendCreated(t, hNonSource, makeIndex(50, 50, 1, defaultHostID, "observer-copy", true))

		ops := getOperations(t, log, oplog.Query{})
		if len(ops) != 1 || ops[0].OriginalInstanceKeyid != "" || ops[0].DisplayMessage != "hub-local-index" {
			t.Fatalf("expected hub local copy untouched without duplicates, got %+v", ops)
		}
	})

	t.Run("source peer authoritatively overwrites prior non-source peer row", func(t *testing.T) {
		log := newTestOpLog(t)
		mapper, err := newRemoteOpIDMapper(log, 64)
		if err != nil {
			t.Fatalf("newRemoteOpIDMapper: %v", err)
		}

		// Simulate an existing row previously synced by an observer peer with Forgot=true.
		observerOp := makeIndex(0, 0, 0, "spoke1", "observer-copy", true)
		observerOp.OriginalInstanceKeyid = "observer-key"
		observerOp.OriginalId = 70
		observerOp.OriginalFlowId = 70
		if err := log.Add(observerOp); err != nil {
			t.Fatalf("log.Add observerOp: %v", err)
		}
		mapper.Set("observer-key", 70, observerOp.Id, 70, observerOp.FlowId)

		hSource := &syncSessionHandlerServer{
			mgr:    &SyncManager{oplog: log},
			peer:   &v1.Multihost_Peer{InstanceId: "spoke1", Keyid: "source-key"},
			mapper: mapper,
			l:      zap.NewNop(),
		}

		// Source peer sends its authoritative copy (Forgot=false).
		sendCreated(t, hSource, makeIndex(12, 12, 5, "spoke1", "authoritative-source", false))

		ops := getOperations(t, log, oplog.Query{})
		if len(ops) != 1 {
			t.Fatalf("expected 1 canonical row after source takeover, got %d", len(ops))
		}
		got := ops[0]
		if got.Id != observerOp.Id || got.OriginalInstanceKeyid != "source-key" || got.OriginalId != 12 ||
			got.DisplayMessage != "authoritative-source" || got.GetOperationIndexSnapshot().GetForgot() {
			t.Fatalf("expected source to adopt row and overwrite fields authoritatively, got %+v", got)
		}
		if prevOpID, _, err := mapper.TranslateOpIdAndFlowID("observer-key", 70, 70); err != nil || prevOpID != 0 {
			t.Fatalf("expected observer opID evicted from mapper, got opID=%d err=%v", prevOpID, err)
		}
	})
}

func TestSyncServer_SendSharedReposSkipsPendingRepos(t *testing.T) {
	t.Parallel()

	perms, err := permissions.NewPermissionSet([]*v1.Multihost_Permission{
		{
			Type:   v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS,
			Scopes: []string{"*"},
		},
	})
	if err != nil {
		t.Fatalf("NewPermissionSet: %v", err)
	}

	h := &syncSessionHandlerServer{
		peer:        &v1.Multihost_Peer{InstanceId: "spoke-1", Keyid: "k-spoke-1"},
		permissions: perms,
		l:           zap.NewNop(),
	}

	activeGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	t.Run("pushes only initialized shared repos and skips pending shared repos", func(t *testing.T) {
		stream := newBidiSyncCommandStream()
		cfg := &v1.Config{
			Instance: "hub-1",
			Repos: []*v1.Repo{
				{Id: "shared-pending", Uri: "/tmp/p1", Guid: "", Shared: true},
				{Id: "shared-active", Uri: "/tmp/a1", Guid: activeGUID, Shared: true},
				{Id: "private-active", Uri: "/tmp/priv", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits), Shared: false},
			},
		}

		sentCount := h.sendSharedReposToClient(stream, cfg)
		if sentCount != 1 {
			t.Fatalf("sendSharedReposToClient() = %d, want 1", sentCount)
		}

		select {
		case item := <-stream.sendChan:
			repos := item.GetSetConfig().GetRepos()
			if len(repos) != 1 || repos[0].Id != "shared-active" || repos[0].Guid != activeGUID || repos[0].OriginInstanceId != "hub-1" {
				t.Fatalf("unexpected SetConfig repos sent: %+v", repos)
			}
		default:
			t.Fatal("expected SetConfig item sent on stream")
		}
	})

	t.Run("sends nothing when all shared repos are pending", func(t *testing.T) {
		stream := newBidiSyncCommandStream()
		cfg := &v1.Config{
			Instance: "hub-1",
			Repos: []*v1.Repo{
				{Id: "shared-pending-1", Uri: "/tmp/p1", Guid: "", Shared: true},
				{Id: "shared-pending-2", Uri: "/tmp/p2", Guid: "", Shared: true},
			},
		}

		sentCount := h.sendSharedReposToClient(stream, cfg)
		if sentCount != 0 {
			t.Fatalf("sendSharedReposToClient() = %d, want 0", sentCount)
		}
		if len(stream.sendChan) != 0 {
			t.Fatalf("expected no SetConfig item when only pending repos exist, got %d items", len(stream.sendChan))
		}
	})
}
