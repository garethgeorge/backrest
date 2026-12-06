package syncapi

import (
	"context"
	"testing"
	"time"

	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/testutil"
	"go.uber.org/zap"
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
