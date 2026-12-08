package syncapi

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/testutil"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/google/go-cmp/cmp"
)

// TestFuzzOperationSync exercises the sync protocol with randomized operation
// mutations (add, update, delete) interleaved with connection drops and
// reconnections. After every round the test asserts that the host's view of
// the client's operations exactly matches the client's local state.
func TestFuzzOperationSync(t *testing.T) {
	testutil.InstallZapLogger(t)

	const (
		numRounds      = 10  // rounds of mutations
		opsPerRound    = 20  // mutations per round
		reconnectEvery = 3   // force reconnect every N rounds
		testTimeout    = 60 * time.Second
	)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "test-uri"},
		},
		Multihost: &v1.Multihost{
			Identity: identity1,
			AuthorizedClients: []*v1.Multihost_Peer{
				{Keyid: identity2.Keyid, InstanceId: defaultClientID},
			},
		},
	}

	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "backrest://" + defaultHostID},
		},
		Multihost: &v1.Multihost{
			Identity: identity2,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       identity1.Keyid,
					InstanceId:  defaultHostID,
					InstanceUrl: fmt.Sprintf("http://%s", peerHostAddr),
					Permissions: []*v1.Multihost_Permission{
						{
							Type:   v1.Multihost_Permission_PERMISSION_READ_OPERATIONS,
							Scopes: []string{"repo:" + defaultRepoID},
						},
					},
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient := newPeerUnderTest(t, peerClientConfig)

	opTempl := &v1.Operation{
		InstanceId:      defaultClientID,
		RepoId:          defaultRepoID,
		RepoGuid:        repoGUID,
		PlanId:          defaultPlanID,
		UnixTimeStartMs: time.Now().UnixMilli() - 1000,
		UnixTimeEndMs:   time.Now().UnixMilli(),
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		Op:              &v1.Operation_OperationBackup{},
	}

	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	query := oplog.Query{}.SetInstanceID(defaultClientID).SetRepoGUID(repoGUID)

	// Track live operations on the client by their ID.
	liveOps := map[int64]*v1.Operation{}

	// Start sync infrastructure.
	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	startSync := func() {
		syncCtx, cancelSync = context.WithCancel(ctx)
		syncWg.Add(2)
		go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
		go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
		tryConnect(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0])
	}
	stopSync := func() {
		cancelSync()
		syncWg.Wait()
	}

	startSync()

	for round := 0; round < numRounds; round++ {
		t.Logf("=== Round %d: %d live ops ===", round, len(liveOps))

		// Reconnect periodically to exercise the RequestOperations catch-up path.
		if round > 0 && round%reconnectEvery == 0 {
			t.Logf("--- reconnecting ---")
			stopSync()
			startSync()
		}

		for i := 0; i < opsPerRound; i++ {
			action := rng.Intn(10)
			switch {
			case action < 5: // 50%: add a new operation
				op := proto.Clone(opTempl).(*v1.Operation)
				op.DisplayMessage = fmt.Sprintf("r%d-op%d", round, i)
				op.UnixTimeStartMs = time.Now().UnixMilli() - int64(rng.Intn(10000))
				op.UnixTimeEndMs = op.UnixTimeStartMs + int64(rng.Intn(5000))
				statuses := []v1.OperationStatus{
					v1.OperationStatus_STATUS_PENDING,
					v1.OperationStatus_STATUS_INPROGRESS,
					v1.OperationStatus_STATUS_SUCCESS,
					v1.OperationStatus_STATUS_ERROR,
				}
				op.Status = statuses[rng.Intn(len(statuses))]
				if err := peerClient.oplog.Add(op); err != nil {
					t.Fatalf("round %d: add: %v", round, err)
				}
				liveOps[op.Id] = op

			case action < 8 && len(liveOps) > 0: // 30%: update a random op
				op := pickRandom(rng, liveOps)
				op = proto.Clone(op).(*v1.Operation)
				op.DisplayMessage = fmt.Sprintf("r%d-op%d-updated", round, i)
				op.Status = v1.OperationStatus_STATUS_SUCCESS
				if err := peerClient.oplog.Update(op); err != nil {
					t.Fatalf("round %d: update: %v", round, err)
				}
				liveOps[op.Id] = op

			case len(liveOps) > 0: // 20%: delete a random op
				op := pickRandom(rng, liveOps)
				if err := peerClient.oplog.Delete(op.Id); err != nil {
					t.Fatalf("round %d: delete: %v", round, err)
				}
				delete(liveOps, op.Id)
			}
		}

		// Wait for the host to converge with the client.
		assertOpsConverge(t, ctx, peerClient, peerHost, query,
			fmt.Sprintf("round %d: ops should converge", round))
	}

	// Final reconnect to exercise one more catch-up after all mutations.
	t.Logf("=== Final reconnect ===")
	stopSync()
	startSync()
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "final: ops should converge after reconnect")

	// Assert no duplicates on the host.
	assertNoDuplicateOriginalIDs(t, peerHost, query)

	stopSync()
}

// TestFuzzOperationSyncOfflineMutations creates operations, syncs, disconnects,
// mutates heavily offline, then reconnects and verifies convergence.
func TestFuzzOperationSyncOfflineMutations(t *testing.T) {
	testutil.InstallZapLogger(t)

	const (
		initialOps  = 20
		offlineOps  = 40
		testTimeout = 15 * time.Second
	)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos:    []*v1.Repo{{Id: defaultRepoID, Guid: repoGUID, Uri: "test-uri"}},
		Multihost: &v1.Multihost{
			Identity:          identity1,
			AuthorizedClients: []*v1.Multihost_Peer{{Keyid: identity2.Keyid, InstanceId: defaultClientID}},
		},
	}

	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos:    []*v1.Repo{{Id: defaultRepoID, Guid: repoGUID, Uri: "backrest://" + defaultHostID}},
		Multihost: &v1.Multihost{
			Identity: identity2,
			KnownHosts: []*v1.Multihost_Peer{{
				Keyid:       identity1.Keyid,
				InstanceId:  defaultHostID,
				InstanceUrl: fmt.Sprintf("http://%s", peerHostAddr),
				Permissions: []*v1.Multihost_Permission{{
					Type:   v1.Multihost_Permission_PERMISSION_READ_OPERATIONS,
					Scopes: []string{"repo:" + defaultRepoID},
				}},
			}},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient := newPeerUnderTest(t, peerClientConfig)

	opTempl := &v1.Operation{
		InstanceId:      defaultClientID,
		RepoId:          defaultRepoID,
		RepoGuid:        repoGUID,
		PlanId:          defaultPlanID,
		UnixTimeStartMs: time.Now().UnixMilli(),
		UnixTimeEndMs:   time.Now().UnixMilli(),
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		Op:              &v1.Operation_OperationBackup{},
	}

	rng := rand.New(rand.NewSource(42)) // deterministic seed
	query := oplog.Query{}.SetInstanceID(defaultClientID).SetRepoGUID(repoGUID)
	liveOps := map[int64]*v1.Operation{}

	// Phase 1: add initial operations while connected
	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	tryConnect(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0])

	for i := 0; i < initialOps; i++ {
		op := proto.Clone(opTempl).(*v1.Operation)
		op.DisplayMessage = fmt.Sprintf("init-%d", i)
		if err := peerClient.oplog.Add(op); err != nil {
			t.Fatalf("init add: %v", err)
		}
		liveOps[op.Id] = op
	}

	assertOpsConverge(t, ctx, peerClient, peerHost, query, "initial sync")

	// Phase 2: disconnect and mutate heavily
	cancelSync()
	syncWg.Wait()

	for i := 0; i < offlineOps; i++ {
		action := rng.Intn(10)
		switch {
		case action < 5: // 50%: add
			op := proto.Clone(opTempl).(*v1.Operation)
			op.DisplayMessage = fmt.Sprintf("offline-add-%d", i)
			if err := peerClient.oplog.Add(op); err != nil {
				t.Fatalf("offline add: %v", err)
			}
			liveOps[op.Id] = op
		case action < 8 && len(liveOps) > 0: // 30%: update
			op := pickRandom(rng, liveOps)
			op = proto.Clone(op).(*v1.Operation)
			op.DisplayMessage = fmt.Sprintf("offline-upd-%d", i)
			if err := peerClient.oplog.Update(op); err != nil {
				t.Fatalf("offline update: %v", err)
			}
			liveOps[op.Id] = op
		case len(liveOps) > 0: // 20%: delete
			op := pickRandom(rng, liveOps)
			if err := peerClient.oplog.Delete(op.Id); err != nil {
				t.Fatalf("offline delete: %v", err)
			}
			delete(liveOps, op.Id)
		}
	}

	// Phase 3: reconnect and verify convergence
	syncCtx, cancelSync = context.WithCancel(ctx)
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	tryConnect(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0])

	assertOpsConverge(t, ctx, peerClient, peerHost, query, "after offline mutations")
	assertNoDuplicateOriginalIDs(t, peerHost, query)

	cancelSync()
	syncWg.Wait()
}

// TestOperationUpdateAfterHostDelete verifies that when the host deletes a synced
// operation locally (leaving a stale entry in remoteOpIDMapper's LRU cache) and the
// client later updates that operation — either over the live stream or via manifest
// catch-up after reconnect — the host evicts the stale mapping, re-inserts the
// operation cleanly, and does not terminate the sync stream.
func TestOperationUpdateAfterHostDelete(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	peerHost, peerClient, peerHostAddr, peerClientAddr, knownHost := newClientHostPairForOpSync(t, repoGUID)
	query := oplog.Query{}.SetInstanceID(defaultClientID).SetRepoGUID(repoGUID)

	hostCtx, cancelHost := context.WithCancel(ctx)
	var hostWg sync.WaitGroup
	hostWg.Add(1)
	go func() { defer hostWg.Done(); runSyncAPIWithCtx(hostCtx, peerHost, peerHostAddr) }()
	t.Cleanup(func() { cancelHost(); hostWg.Wait() })

	clientCtx, cancelClient := context.WithCancel(ctx)
	var clientWg sync.WaitGroup
	startClient := func() {
		clientCtx, cancelClient = context.WithCancel(ctx)
		clientWg.Add(1)
		go func() { defer clientWg.Done(); runSyncAPIWithCtx(clientCtx, peerClient, peerClientAddr) }()
		tryConnect(t, ctx, peerClient, knownHost)
	}
	stopClient := func() {
		cancelClient()
		clientWg.Wait()
	}

	startClient()
	t.Cleanup(func() {
		cancelClient()
		clientWg.Wait()
	})

	now := time.Now().UnixMilli()
	op := &v1.Operation{
		InstanceId:      defaultClientID,
		RepoId:          defaultRepoID,
		RepoGuid:        repoGUID,
		PlanId:          defaultPlanID,
		UnixTimeStartMs: now - 1000,
		UnixTimeEndMs:   now,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		DisplayMessage:  "snapshot-initial",
		Op: &v1.Operation_OperationIndexSnapshot{
			OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{
					Id:         "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
					UnixTimeMs: now - 1000,
				},
			},
		},
	}
	if err := peerClient.oplog.Add(op); err != nil {
		t.Fatalf("client oplog.Add: %v", err)
	}
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "initial sync")

	// Update once so the host's LRU is guaranteed to cache the local ID mapping.
	op.DisplayMessage = "snapshot-cached"
	if err := peerClient.oplog.Update(op); err != nil {
		t.Fatalf("client oplog.Update (populate cache): %v", err)
	}
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "sync before host delete")

	hostOps := getOperations(t, peerHost.oplog, query)
	if len(hostOps) != 1 {
		t.Fatalf("expected 1 host op before delete, got %d", len(hostOps))
	}

	// Phase 1: host deletes the op locally while the stream is live; client updates it (forgot=true).
	stopWatch := watchNonConnectedStates(t, peerClient, knownHost.Keyid)
	if err := peerHost.oplog.Delete(hostOps[0].Id); err != nil {
		t.Fatalf("host oplog.Delete: %v", err)
	}

	op.DisplayMessage = "snapshot-forgot-after-host-gc"
	op.GetOperationIndexSnapshot().Forgot = true
	if err := peerClient.oplog.Update(op); err != nil {
		t.Fatalf("client oplog.Update after host delete: %v", err)
	}
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "live update after host delete")
	assertNoDuplicateOriginalIDs(t, peerHost, query)

	// Update a second time to verify the mapper now tracks the newly allocated host ID.
	op.DisplayMessage = "snapshot-updated-twice"
	if err := peerClient.oplog.Update(op); err != nil {
		t.Fatalf("client second oplog.Update: %v", err)
	}
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "second update after re-insert")
	assertNoDuplicateOriginalIDs(t, peerHost, query)
	stopWatch()

	// Phase 2: disconnect client (keeping host BackrestSyncHandler & mapper alive),
	// delete the re-inserted op on the host, then reconnect and verify manifest catch-up succeeds.
	stopClient()
	hostOps = getOperations(t, peerHost.oplog, query)
	if len(hostOps) != 1 {
		t.Fatalf("expected 1 host op before reconnect delete, got %d", len(hostOps))
	}
	if err := peerHost.oplog.Delete(hostOps[0].Id); err != nil {
		t.Fatalf("host oplog.Delete before reconnect: %v", err)
	}

	startClient()
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "reconnect manifest catch-up after host delete")
	assertNoDuplicateOriginalIDs(t, peerHost, query)
}

// TestOperationDeleteWhenMissingOnHost verifies that when the client deletes an
// operation that the host already deleted locally, the host handles the missing
// operation gracefully without terminating the sync stream.
func TestOperationDeleteWhenMissingOnHost(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	peerHost, peerClient, peerHostAddr, peerClientAddr, knownHost := newClientHostPairForOpSync(t, repoGUID)
	query := oplog.Query{}.SetInstanceID(defaultClientID).SetRepoGUID(repoGUID)

	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	defer func() {
		cancelSync()
		syncWg.Wait()
	}()
	tryConnect(t, ctx, peerClient, knownHost)

	now := time.Now().UnixMilli()
	makeOp := func(msg string) *v1.Operation {
		return &v1.Operation{
			InstanceId:      defaultClientID,
			RepoId:          defaultRepoID,
			RepoGuid:        repoGUID,
			PlanId:          defaultPlanID,
			UnixTimeStartMs: now - 1000,
			UnixTimeEndMs:   now,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			DisplayMessage:  msg,
			Op:              &v1.Operation_OperationBackup{},
		}
	}
	op1 := makeOp("op-to-delete")
	op2 := makeOp("op-to-keep")
	if err := peerClient.oplog.Add(op1, op2); err != nil {
		t.Fatalf("client oplog.Add: %v", err)
	}
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "initial sync")

	var hostOp1ID int64
	for _, hostOp := range getOperations(t, peerHost.oplog, query) {
		if hostOp.OriginalId == op1.Id {
			hostOp1ID = hostOp.Id
		}
	}
	if hostOp1ID == 0 {
		t.Fatalf("failed to find host copy of op1")
	}

	stopWatch := watchNonConnectedStates(t, peerClient, knownHost.Keyid)

	// Host deletes op1 first; then client deletes op1.
	if err := peerHost.oplog.Delete(hostOp1ID); err != nil {
		t.Fatalf("host oplog.Delete: %v", err)
	}
	if err := peerClient.oplog.Delete(op1.Id); err != nil {
		t.Fatalf("client oplog.Delete: %v", err)
	}

	// Update op2 right after to prove the sync stream stayed open and healthy.
	op2.DisplayMessage = "op-to-keep-updated"
	if err := peerClient.oplog.Update(op2); err != nil {
		t.Fatalf("client oplog.Update(op2): %v", err)
	}
	assertOpsConverge(t, ctx, peerClient, peerHost, query, "converge after missing delete")
	stopWatch()
}

// TestSyncClient_DoesNotForwardForeignInstanceSnapshots verifies that when a
// client indexes snapshots in a shared repo (e.g. Backblaze B2) whose tags belong
// to another instance or are unassociated, the client does NOT forward those
// OperationIndexSnapshot ops to the hub — neither live nor via manifest sync
// on reconnect.
func TestSyncClient_DoesNotForwardForeignInstanceSnapshots(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	peerHost, peerClient, peerHostAddr, peerClientAddr, knownHost := newClientHostPairForOpSync(t, repoGUID)

	const (
		ownSnapID          = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		ownLiveSnapID      = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		ownReconnectSnapID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		foreignSnapID      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		unassocSnapID      = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	)

	now := time.Now().UnixMilli()
	makeIndexSnapOp := func(instID, snapID, msg string) *v1.Operation {
		return &v1.Operation{
			InstanceId:      instID,
			RepoId:          defaultRepoID,
			RepoGuid:        repoGUID,
			PlanId:          defaultPlanID,
			UnixTimeStartMs: now,
			UnixTimeEndMs:   now + 100,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:      snapID,
			DisplayMessage:  msg,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{
						Id:         snapID,
						UnixTimeMs: now,
					},
				},
			},
		}
	}

	// Pre-populate client oplog before initial manifest sync:
	// one owned by defaultClientID, one owned by another instance, one unassociated.
	ownOffline := makeIndexSnapOp(defaultClientID, ownSnapID, "own-offline")
	foreignOffline := makeIndexSnapOp("other-peer", foreignSnapID, "foreign-offline")
	unassocOffline := makeIndexSnapOp("_unassociated_", unassocSnapID, "unassoc-offline")
	if err := peerClient.oplog.Add(ownOffline, foreignOffline, unassocOffline); err != nil {
		t.Fatalf("client oplog.Add offline: %v", err)
	}

	// Start sync (manifest catch-up path).
	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	startSync := func() {
		syncCtx, cancelSync = context.WithCancel(ctx)
		syncWg.Add(2)
		go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
		go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
		tryConnect(t, ctx, peerClient, knownHost)
	}
	stopSync := func() {
		cancelSync()
		syncWg.Wait()
	}

	startSync()
	defer stopSync()

	// Add live operations as well: foreign instance must not be forwarded live,
	// while own-instance op must converge.
	foreignLive := makeIndexSnapOp("other-peer", foreignSnapID, "foreign-live")
	ownLive := makeIndexSnapOp(defaultClientID, ownLiveSnapID, "own-live")
	if err := peerClient.oplog.Add(foreignLive, ownLive); err != nil {
		t.Fatalf("client oplog.Add live: %v", err)
	}

	err := testutil.Retry(t, ctx, func() error {
		hostOps := getOperations(t, peerHost.oplog, oplog.Query{}.SetRepoGUID(repoGUID))
		var gotMsgs []string
		for _, op := range hostOps {
			if op.InstanceId != defaultClientID {
				return fmt.Errorf("unexpected foreign instance op on host: %+v", op)
			}
			gotMsgs = append(gotMsgs, op.DisplayMessage)
		}
		if len(gotMsgs) != 2 {
			return fmt.Errorf("waiting for 2 own ops on host, got %v", gotMsgs)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("initial/live sync check failed: %v", err)
	}

	// Reconnect to force a full manifest exchange again and confirm foreign ops still do not sync.
	stopSync()
	startSync()

	// Add one more own-instance op after reconnect as a synchronization barrier.
	ownAfterReconnect := makeIndexSnapOp(defaultClientID, ownReconnectSnapID, "own-after-reconnect")
	if err := peerClient.oplog.Add(ownAfterReconnect); err != nil {
		t.Fatalf("client oplog.Add after reconnect: %v", err)
	}

	err = testutil.Retry(t, ctx, func() error {
		hostOps := getOperations(t, peerHost.oplog, oplog.Query{}.SetRepoGUID(repoGUID))
		for _, op := range hostOps {
			if op.InstanceId != defaultClientID {
				return fmt.Errorf("unexpected foreign instance op on host after reconnect: %+v", op)
			}
		}
		if len(hostOps) != 3 {
			return fmt.Errorf("waiting for 3 own ops on host after reconnect, got %d", len(hostOps))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("post-reconnect sync check failed: %v", err)
	}
}

// --- helpers ---

func newClientHostPairForOpSync(t *testing.T, repoGUID string) (*peerUnderTest, *peerUnderTest, string, string, *v1.Multihost_Peer) {
	t.Helper()
	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos:    []*v1.Repo{{Id: defaultRepoID, Guid: repoGUID, Uri: "test-uri"}},
		Multihost: &v1.Multihost{
			Identity:          identity1,
			AuthorizedClients: []*v1.Multihost_Peer{{Keyid: identity2.Keyid, InstanceId: defaultClientID}},
		},
	}

	knownHost := &v1.Multihost_Peer{
		Keyid:       identity1.Keyid,
		InstanceId:  defaultHostID,
		InstanceUrl: fmt.Sprintf("http://%s", peerHostAddr),
		Permissions: []*v1.Multihost_Permission{{
			Type:   v1.Multihost_Permission_PERMISSION_READ_OPERATIONS,
			Scopes: []string{"repo:" + defaultRepoID},
		}},
	}

	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos:    []*v1.Repo{{Id: defaultRepoID, Guid: repoGUID, Uri: "backrest://" + defaultHostID}},
		Multihost: &v1.Multihost{
			Identity:   identity2,
			KnownHosts: []*v1.Multihost_Peer{knownHost},
		},
	}

	return newPeerUnderTest(t, peerHostConfig), newPeerUnderTest(t, peerClientConfig), peerHostAddr, peerClientAddr, knownHost
}

func watchNonConnectedStates(t *testing.T, peer *peerUnderTest, peerKeyID string) func() {
	t.Helper()
	ch := peer.manager.peerStateManager.OnStateChanged().Subscribe()
	var mu sync.Mutex
	var badStates []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for st := range ch {
			if st.KeyID == peerKeyID && st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
				mu.Lock()
				badStates = append(badStates, fmt.Sprintf("%v (%s)", st.ConnectionState, st.ConnectionStateMessage))
				mu.Unlock()
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			peer.manager.peerStateManager.OnStateChanged().Unsubscribe(ch)
			wg.Wait()
			mu.Lock()
			defer mu.Unlock()
			if len(badStates) > 0 {
				t.Fatalf("expected sync stream to remain connected, observed non-CONNECTED states: %v", badStates)
			}
		})
	}
}

func pickRandom(rng *rand.Rand, m map[int64]*v1.Operation) *v1.Operation {
	keys := make([]int64, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return m[keys[rng.Intn(len(keys))]]
}

func assertOpsConverge(t *testing.T, ctx context.Context, client, host *peerUnderTest, query oplog.Query, msg string) {
	t.Helper()
	err := testutil.Retry(t, ctx, func() error {
		clientOps := getOperations(t, client.oplog, query)
		hostOps := getOperations(t, host.oplog, query)

		// Normalize: clear locally-assigned fields that differ between peers.
		normalize := func(ops []*v1.Operation) []*v1.Operation {
			out := make([]*v1.Operation, len(ops))
			for i, op := range ops {
				c := proto.Clone(op).(*v1.Operation)
				c.Id = 0
				c.FlowId = 0
				c.OriginalId = 0
				c.OriginalFlowId = 0
				c.OriginalInstanceKeyid = ""
				c.Modno = 0
				out[i] = c
			}
			return out
		}

		cn := normalize(clientOps)
		hn := normalize(hostOps)

		sortByMessage := func(a, b *v1.Operation) int {
			if a.DisplayMessage < b.DisplayMessage {
				return -1
			}
			if a.DisplayMessage > b.DisplayMessage {
				return 1
			}
			return 0
		}

		sortByMessageStable(cn, sortByMessage)
		sortByMessageStable(hn, sortByMessage)

		if len(cn) == 0 && len(hn) == 0 {
			return nil // both empty is fine
		}
		if diff := cmp.Diff(cn, hn, protocmp.Transform()); diff != "" {
			return fmt.Errorf("not converged (client has %d, host has %d): %s", len(clientOps), len(hostOps), diff)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
}

func sortByMessageStable(ops []*v1.Operation, cmp func(a, b *v1.Operation) int) {
	for i := 1; i < len(ops); i++ {
		for j := i; j > 0 && cmp(ops[j-1], ops[j]) > 0; j-- {
			ops[j-1], ops[j] = ops[j], ops[j-1]
		}
	}
}

func assertNoDuplicateOriginalIDs(t *testing.T, peer *peerUnderTest, query oplog.Query) {
	t.Helper()
	ops := getOperations(t, peer.oplog, query)
	seen := map[int64]bool{}
	for _, op := range ops {
		origID := op.OriginalId
		if origID == 0 {
			continue
		}
		if seen[origID] {
			t.Errorf("duplicate original_id %d found on host", origID)
		}
		seen[origID] = true
	}
}
