package syncapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/gen/go/v1sync/v1syncconnect"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/testutil"
)

func TestValidatePairingSecret(t *testing.T) {
	now := time.Unix(1000, 0)

	tokens := []*v1.Multihost_PairingToken{
		{
			Secret:        "valid-secret",
			Label:         "test-token",
			CreatedAtUnix: 900,
			ExpiresAtUnix: 2000,
			MaxUses:       3,
			Uses:          1,
		},
		{
			Secret:        "unlimited-token",
			Label:         "unlimited",
			CreatedAtUnix: 900,
			ExpiresAtUnix: 0, // no expiry
			MaxUses:       0, // unlimited uses
			Uses:          100,
		},
	}

	tests := []struct {
		name      string
		secret    string
		tokens    []*v1.Multihost_PairingToken
		now       time.Time
		wantLabel string
		wantErr   bool
	}{
		{
			name:      "valid secret",
			secret:    "valid-secret",
			tokens:    tokens,
			now:       now,
			wantLabel: "test-token",
		},
		{
			name:      "unlimited token",
			secret:    "unlimited-token",
			tokens:    tokens,
			now:       now,
			wantLabel: "unlimited",
		},
		{
			name:    "empty secret",
			secret:  "",
			tokens:  tokens,
			now:     now,
			wantErr: true,
		},
		{
			name:    "wrong secret",
			secret:  "wrong-secret",
			tokens:  tokens,
			now:     now,
			wantErr: true,
		},
		{
			name:   "expired token",
			secret: "valid-secret",
			tokens: []*v1.Multihost_PairingToken{
				{
					Secret:        "valid-secret",
					Label:         "expired",
					ExpiresAtUnix: 500,
					MaxUses:       0,
				},
			},
			now:     now,
			wantErr: true,
		},
		{
			name:   "max uses reached",
			secret: "valid-secret",
			tokens: []*v1.Multihost_PairingToken{
				{
					Secret:  "valid-secret",
					Label:   "exhausted",
					MaxUses: 2,
					Uses:    2,
				},
			},
			now:     now,
			wantErr: true,
		},
		{
			name:    "nil tokens",
			secret:  "anything",
			tokens:  nil,
			now:     now,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			token, err := ValidatePairingSecret(tc.secret, tc.tokens, tc.now)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if token.Label != tc.wantLabel {
				t.Errorf("label = %q, want %q", token.Label, tc.wantLabel)
			}
		})
	}
}

func TestPairingTokenFlow(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	pairingSecret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatalf("failed to generate pairing secret: %v", err)
	}

	// Host has a pairing token but NO authorized clients yet.
	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity:          identity1,
			AuthorizedClients: []*v1.Multihost_Peer{}, // empty — client not pre-authorized
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        pairingSecret,
					Label:         "test-pairing",
					CreatedAtUnix: time.Now().Unix(),
					ExpiresAtUnix: time.Now().Add(1 * time.Hour).Unix(),
					MaxUses:       1,
					Uses:          0,
				},
			},
		},
	}

	// Client knows about the host and has the pairing secret.
	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity: identity2,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                identity1.Keyid,
					InstanceId:           defaultHostID,
					InstanceUrl:          fmt.Sprintf("http://%s", peerHostAddr),
					InitialPairingSecret: pairingSecret,
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient := newPeerUnderTest(t, peerClientConfig)

	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	defer func() {
		cancelSync()
		syncWg.Wait()
	}()

	// The client should successfully connect via the pairing token.
	tryConnect(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0])

	// The server pairs the client during its own runSync handshake handling, which
	// runs concurrently with — and may finish slightly after — the client reaching
	// CONNECTED state. Poll for the host config to reflect the pairing.
	var hostConfig *v1.Config
	testutil.Try(t, ctx, func() error {
		var err error
		hostConfig, err = peerHost.configMgr.Get()
		if err != nil {
			return fmt.Errorf("get host config: %w", err)
		}
		if len(hostConfig.Multihost.AuthorizedClients) != 1 {
			return fmt.Errorf("expected 1 authorized client, got %d", len(hostConfig.Multihost.AuthorizedClients))
		}
		return nil
	})

	ac := hostConfig.Multihost.AuthorizedClients[0]
	if ac.Keyid != identity2.Keyid {
		t.Errorf("authorized client keyid = %q, want %q", ac.Keyid, identity2.Keyid)
	}
	if ac.InstanceId != defaultClientID {
		t.Errorf("authorized client instance id = %q, want %q", ac.InstanceId, defaultClientID)
	}

	// Verify the pairing token was consumed (max_uses=1, so it should be removed).
	if len(hostConfig.Multihost.PairingTokens) != 0 {
		t.Errorf("expected 0 pairing tokens after consumption, got %d", len(hostConfig.Multihost.PairingTokens))
	}

	// Verify the client cleared InitialPairingSecret once server authorization was confirmed.
	testutil.Try(t, ctx, func() error {
		clientCfg, err := peerClient.configMgr.Get()
		if err != nil {
			return err
		}
		if len(clientCfg.GetMultihost().GetKnownHosts()) != 1 {
			return fmt.Errorf("expected 1 known host, got %d", len(clientCfg.GetMultihost().GetKnownHosts()))
		}
		if secret := clientCfg.Multihost.KnownHosts[0].GetInitialPairingSecret(); secret != "" {
			return fmt.Errorf("expected client pairing secret to be cleared, still %q", secret)
		}
		return nil
	})
}

func TestPairingTokenFlow_Stress(t *testing.T) {
	testutil.InstallZapLogger(t)

	for i := 0; i < 10; i++ {
		t.Run(fmt.Sprintf("round-%d", i), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			hostKey, err := cryptoutil.GeneratePrivateKey()
			if err != nil {
				t.Fatal(err)
			}
			clientKey, err := cryptoutil.GeneratePrivateKey()
			if err != nil {
				t.Fatal(err)
			}
			pairingSecret, err := cryptoutil.GeneratePairingSecret()
			if err != nil {
				t.Fatal(err)
			}

			peerHost := newPeerUnderTest(t, &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: defaultHostID,
				Multihost: &v1.Multihost{
					Identity: hostKey,
					PairingTokens: []*v1.Multihost_PairingToken{
						{
							Secret:        pairingSecret,
							Label:         fmt.Sprintf("stress-%d", i),
							CreatedAtUnix: time.Now().Unix(),
							ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
							MaxUses:       1,
						},
					},
				},
			})
			hostAddr := startH2CSyncServerOnly(t, peerHost)

			peerClient := newPeerUnderTest(t, &v1.Config{
				Version:  migrations.CurrentVersion,
				Instance: defaultClientID,
				Multihost: &v1.Multihost{
					Identity: clientKey,
					KnownHosts: []*v1.Multihost_Peer{
						{
							Keyid:                hostKey.Keyid,
							InstanceId:           defaultHostID,
							InstanceUrl:          fmt.Sprintf("http://%s", hostAddr),
							InitialPairingSecret: pairingSecret,
						},
					},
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

			testutil.Try(t, ctx, func() error {
				hostCfg, err := peerHost.configMgr.Get()
				if err != nil {
					return err
				}
				if len(hostCfg.GetMultihost().GetAuthorizedClients()) != 1 || len(hostCfg.GetMultihost().GetPairingTokens()) != 0 {
					return fmt.Errorf("round %d: waiting for host pairing commit (clients=%d, tokens=%d)",
						i, len(hostCfg.GetMultihost().GetAuthorizedClients()), len(hostCfg.GetMultihost().GetPairingTokens()))
				}
				clientCfg, err := peerClient.configMgr.Get()
				if err != nil {
					return err
				}
				if clientCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
					return fmt.Errorf("round %d: waiting for client pairing secret to clear", i)
				}
				st := peerClient.manager.peerStateManager.GetPeerState(hostKey.Keyid)
				if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
					return fmt.Errorf("round %d: waiting for CONNECTED state, got %+v", i, st)
				}
				return nil
			})
		})
	}
}

func TestPairingTokenExpiredRejected(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	pairingSecret, _ := cryptoutil.GeneratePairingSecret()

	// Host has an expired pairing token.
	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity:          identity1,
			AuthorizedClients: []*v1.Multihost_Peer{},
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        pairingSecret,
					Label:         "expired-token",
					CreatedAtUnix: time.Now().Add(-2 * time.Hour).Unix(),
					ExpiresAtUnix: time.Now().Add(-1 * time.Hour).Unix(), // expired 1 hour ago
					MaxUses:       0,
				},
			},
		},
	}

	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity: identity2,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                identity1.Keyid,
					InstanceId:           defaultHostID,
					InstanceUrl:          fmt.Sprintf("http://%s", peerHostAddr),
					InitialPairingSecret: pairingSecret,
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient := newPeerUnderTest(t, peerClientConfig)

	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	defer func() {
		cancelSync()
		syncWg.Wait()
	}()

	// Connection should fail with auth error.
	waitForConnectionState(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0], v1sync.ConnectionState_CONNECTION_STATE_ERROR_AUTH)

	// Host should still have no authorized clients.
	hostConfig, _ := peerHost.configMgr.Get()
	if len(hostConfig.Multihost.AuthorizedClients) != 0 {
		t.Errorf("expected 0 authorized clients, got %d", len(hostConfig.Multihost.AuthorizedClients))
	}

	// Client should not clear InitialPairingSecret when pairing was rejected.
	clientConfig, _ := peerClient.configMgr.Get()
	if got := clientConfig.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret(); got != pairingSecret {
		t.Errorf("expected client pairing secret %q to be preserved after rejection, got %q", pairingSecret, got)
	}
}

func TestPairingTokenMaxUsesEnforced(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	peerHostAddr := testutil.AllocOpenBindAddr(t)

	pairingSecret, _ := cryptoutil.GeneratePairingSecret()

	identity3, _ := cryptoutil.GeneratePrivateKey()

	// Host has a pairing token with max_uses=1.
	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity:          identity1,
			AuthorizedClients: []*v1.Multihost_Peer{},
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        pairingSecret,
					Label:         "single-use",
					CreatedAtUnix: time.Now().Unix(),
					ExpiresAtUnix: time.Now().Add(1 * time.Hour).Unix(),
					MaxUses:       1,
					Uses:          0,
				},
			},
		},
	}

	// First client pairs successfully.
	peerClient1Config := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "client-1",
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity: identity2,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                identity1.Keyid,
					InstanceId:           defaultHostID,
					InstanceUrl:          fmt.Sprintf("http://%s", peerHostAddr),
					InitialPairingSecret: pairingSecret,
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient1 := newPeerUnderTest(t, peerClient1Config)

	var wg sync.WaitGroup
	syncCtx, cancelSync := context.WithCancel(ctx)

	wg.Add(2)
	go func() { defer wg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() {
		defer wg.Done()
		peerClient1Addr := testutil.AllocOpenBindAddr(t)
		runSyncAPIWithCtx(syncCtx, peerClient1, peerClient1Addr)
	}()

	tryConnect(t, ctx, peerClient1, peerClient1Config.Multihost.KnownHosts[0])

	// Wait for the host to finish persisting client-1 and consuming the single-use
	// pairing token; the server pairs concurrently with the client reaching CONNECTED.
	testutil.Try(t, ctx, func() error {
		hostCfg, err := peerHost.configMgr.Get()
		if err != nil {
			return err
		}
		if len(hostCfg.GetMultihost().GetAuthorizedClients()) != 1 || len(hostCfg.GetMultihost().GetPairingTokens()) != 0 {
			return fmt.Errorf("waiting for client-1 pairing commit on host (clients=%d, tokens=%d)",
				len(hostCfg.GetMultihost().GetAuthorizedClients()), len(hostCfg.GetMultihost().GetPairingTokens()))
		}
		return nil
	})

	// Stop first client, start second client with same pairing secret.
	cancelSync()
	wg.Wait()

	peerClient2Config := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "client-2",
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity: identity3,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:                identity1.Keyid,
					InstanceId:           defaultHostID,
					InstanceUrl:          fmt.Sprintf("http://%s", peerHostAddr),
					InitialPairingSecret: pairingSecret,
				},
			},
		},
	}

	peerClient2 := newPeerUnderTest(t, peerClient2Config)

	startRunningSyncAPI(t, peerHost, peerHostAddr)
	startRunningSyncAPI(t, peerClient2, testutil.AllocOpenBindAddr(t))

	// Second client should fail — token is consumed.
	waitForConnectionState(t, ctx, peerClient2, peerClient2Config.Multihost.KnownHosts[0], v1sync.ConnectionState_CONNECTION_STATE_ERROR_AUTH)
}

// TestRepairPeerPreservesLiveBackupProgress reproduces GitHub #1363 end-to-end:
// pair peer -> stream live OperationBackup progress -> delete peer on host & client
// (Modno++ / RefreshConfig) -> re-pair with a regenerated pairing token -> trigger
// new OperationBackup progress updates -> verify live status updates flow cleanly
// both into the host oplog and to live oplog subscribers, and verify snapshot
// sync-state queries complete without context cancellation errors.
func TestRepairPeerPreservesLiveBackupProgress(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	hostKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	token1, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatal(err)
	}
	token2, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		t.Fatal(err)
	}

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	peerHost := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "local:///tmp/host-repo"},
		},
		Multihost: &v1.Multihost{
			Identity: hostKey,
			PairingTokens: []*v1.Multihost_PairingToken{
				{
					Secret:        token1,
					Label:         "pair-1",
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

	knownHostWithToken := func(secret string, perms []*v1.Multihost_Permission) *v1.Multihost_Peer {
		return &v1.Multihost_Peer{
			Keyid:                hostKey.Keyid,
			InstanceId:           defaultHostID,
			InstanceUrl:          fmt.Sprintf("http://%s", peerHostAddr),
			InitialPairingSecret: secret,
			Permissions:          perms,
		}
	}

	peerClient := newPeerUnderTest(t, &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos: []*v1.Repo{
			{Id: defaultRepoID, Guid: repoGUID, Uri: "local:///tmp/client-repo"},
		},
		Plans: []*v1.Plan{
			{Id: defaultPlanID, Repo: defaultRepoID, Paths: []string{"/data"}},
		},
		Multihost: &v1.Multihost{
			Identity: clientKey,
			KnownHosts: []*v1.Multihost_Peer{
				knownHostWithToken(token1, []*v1.Multihost_Permission{
					{Type: v1.Multihost_Permission_PERMISSION_READ_OPERATIONS, Scopes: []string{"*"}},
					{Type: v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS},
				}),
			},
		},
	})

	// Subscribe to live oplog events on the host (mirroring BackrestHandler.GetOperationEvents).
	var liveEventsMu sync.Mutex
	var liveEvents []*v1.Operation
	hostOplogSub := peerHost.oplog.Subscribe()
	var subWg sync.WaitGroup
	subWg.Add(1)
	go func() {
		defer subWg.Done()
		for ev := range hostOplogSub.Events() {
			liveEventsMu.Lock()
			liveEvents = append(liveEvents, ev.Ops...)
			liveEventsMu.Unlock()
		}
	}()
	t.Cleanup(func() {
		peerHost.oplog.Unsubscribe(hostOplogSub)
		subWg.Wait()
	})

	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	defer func() {
		cancelSync()
		syncWg.Wait()
	}()

	// Phase 1: initial pairing & live OperationBackup progress updates.
	tryConnect(t, ctx, peerClient, knownHostWithToken(token1, nil))
	testutil.Try(t, ctx, func() error {
		hostCfg, err := peerHost.configMgr.Get()
		if err != nil {
			return err
		}
		if len(hostCfg.GetMultihost().GetAuthorizedClients()) != 1 || len(hostCfg.GetMultihost().GetPairingTokens()) != 0 {
			return fmt.Errorf("waiting for initial pairing on host")
		}
		clientCfg, err := peerClient.configMgr.Get()
		if err != nil {
			return err
		}
		if len(clientCfg.GetMultihost().GetKnownHosts()) != 1 || clientCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
			return fmt.Errorf("waiting for initial pairing secret to clear on client")
		}
		return nil
	})

	makeBackupOp := func(bytesDone, totalBytes int64, status v1.OperationStatus, msg string) *v1.Operation {
		now := time.Now().UnixMilli()
		return &v1.Operation{
			InstanceId:      defaultClientID,
			RepoId:          defaultRepoID,
			RepoGuid:        repoGUID,
			PlanId:          defaultPlanID,
			UnixTimeStartMs: now,
			Status:          status,
			DisplayMessage:  msg,
			Op: &v1.Operation_OperationBackup{
				OperationBackup: &v1.OperationBackup{
					LastStatus: &v1.BackupProgressEntry{
						Entry: &v1.BackupProgressEntry_Status{
							Status: &v1.BackupProgressStatusEntry{
								PercentDone: float64(bytesDone) / float64(totalBytes),
								TotalBytes:  totalBytes,
								BytesDone:   bytesDone,
							},
						},
					},
				},
			},
		}
	}

	waitForLiveBackupBytes := func(wantMsg string, wantBytes int64, wantStatus v1.OperationStatus) {
		t.Helper()
		testutil.Try(t, ctx, func() error {
			liveEventsMu.Lock()
			defer liveEventsMu.Unlock()
			for _, op := range liveEvents {
				if op.GetOriginalInstanceKeyid() != clientKey.Keyid || op.GetDisplayMessage() != wantMsg {
					continue
				}
				st := op.GetOperationBackup().GetLastStatus().GetStatus()
				if op.GetStatus() == wantStatus && st != nil && st.GetBytesDone() == wantBytes {
					return nil
				}
			}
			return fmt.Errorf("waiting for live host oplog event msg=%q status=%v bytesDone=%d", wantMsg, wantStatus, wantBytes)
		})
	}

	op1 := makeBackupOp(100, 1000, v1.OperationStatus_STATUS_INPROGRESS, "backup-1")
	if err := peerClient.oplog.Add(op1); err != nil {
		t.Fatalf("add op1: %v", err)
	}
	waitForLiveBackupBytes("backup-1", 100, v1.OperationStatus_STATUS_INPROGRESS)

	op1.GetOperationBackup().LastStatus.GetStatus().BytesDone = 500
	op1.GetOperationBackup().LastStatus.GetStatus().PercentDone = 0.5
	if err := peerClient.oplog.Update(op1); err != nil {
		t.Fatalf("update op1 progress: %v", err)
	}
	waitForLiveBackupBytes("backup-1", 500, v1.OperationStatus_STATUS_INPROGRESS)

	op1.Status = v1.OperationStatus_STATUS_ERROR
	op1.UnixTimeEndMs = time.Now().UnixMilli()
	op1.DisplayMessage = "backup-1-finished"
	if err := peerClient.oplog.Update(op1); err != nil {
		t.Fatalf("finish op1: %v", err)
	}
	waitForLiveBackupBytes("backup-1-finished", 500, v1.OperationStatus_STATUS_ERROR)

	// Phase 2: remove peer from both host and client configs (Modno++ / RefreshConfig).
	if err := peerHost.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.AuthorizedClients = nil
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("remove authorized client on host: %v", err)
	}
	if err := peerHost.orchestrator.RefreshConfig(); err != nil {
		t.Fatalf("host orchestrator RefreshConfig after delete: %v", err)
	}

	if err := peerClient.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.KnownHosts = nil
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("remove known host on client: %v", err)
	}
	if err := peerClient.orchestrator.RefreshConfig(); err != nil {
		t.Fatalf("client orchestrator RefreshConfig after delete: %v", err)
	}

	testutil.Try(t, ctx, func() error {
		if peerHost.manager.GetConnectedPeer(clientKey.Keyid) != nil {
			return errors.New("waiting for host to disconnect deleted client")
		}
		if len(peerClient.manager.GetSyncClients()) != 0 {
			return errors.New("waiting for client to stop sync client after removal")
		}
		return nil
	})

	// Phase 3: simulate host GC purging the deleted peer's history while un-paired,
	// then regenerate a token and re-pair with remote-control permissions.
	var deletedHostOpIDs []int64
	if err := peerHost.oplog.QueryMetadata(oplog.Query{}.SetOriginalInstanceKeyid(clientKey.Keyid), func(meta oplog.OpMetadata) error {
		deletedHostOpIDs = append(deletedHostOpIDs, meta.ID)
		return nil
	}); err != nil {
		t.Fatalf("query host ops for removed peer: %v", err)
	}
	if len(deletedHostOpIDs) > 0 {
		if err := peerHost.oplog.Delete(deletedHostOpIDs...); err != nil {
			t.Fatalf("host oplog delete simulating GC: %v", err)
		}
	}

	if err := peerHost.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.PairingTokens = append(cfg.Multihost.PairingTokens, &v1.Multihost_PairingToken{
			Secret:        token2,
			Label:         "pair-2",
			CreatedAtUnix: time.Now().Unix(),
			ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
			MaxUses:       1,
			Permissions: []*v1.Multihost_Permission{
				{Type: v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS},
				{Type: v1.Multihost_Permission_PERMISSION_READ_WRITE_CONFIG, Scopes: []string{"*"}},
			},
		})
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("add regenerated pairing token on host: %v", err)
	}
	if err := peerHost.orchestrator.RefreshConfig(); err != nil {
		t.Fatalf("host orchestrator RefreshConfig after token2: %v", err)
	}

	if err := peerClient.configMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Multihost.KnownHosts = []*v1.Multihost_Peer{
			knownHostWithToken(token2, []*v1.Multihost_Permission{
				{Type: v1.Multihost_Permission_PERMISSION_READ_OPERATIONS, Scopes: []string{"*"}},
				{Type: v1.Multihost_Permission_PERMISSION_READ_WRITE_CONFIG, Scopes: []string{"*"}},
				{Type: v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS},
			}),
		}
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("re-add known host on client: %v", err)
	}
	if err := peerClient.orchestrator.RefreshConfig(); err != nil {
		t.Fatalf("client orchestrator RefreshConfig after re-add: %v", err)
	}

	testutil.Try(t, ctx, func() error {
		hostCfg, err := peerHost.configMgr.Get()
		if err != nil {
			return err
		}
		if len(hostCfg.GetMultihost().GetAuthorizedClients()) != 1 || len(hostCfg.GetMultihost().GetPairingTokens()) != 0 {
			return fmt.Errorf("waiting for second pairing on host")
		}
		clientCfg, err := peerClient.configMgr.Get()
		if err != nil {
			return err
		}
		if len(clientCfg.GetMultihost().GetKnownHosts()) != 1 || clientCfg.GetMultihost().GetKnownHosts()[0].GetInitialPairingSecret() != "" {
			return fmt.Errorf("waiting for second pairing secret to clear on client")
		}
		if peerHost.manager.GetConnectedPeer(clientKey.Keyid) == nil {
			return fmt.Errorf("waiting for host connected peer handle after re-pair")
		}
		st := peerHost.manager.peerStateManager.GetPeerState(clientKey.Keyid)
		if st == nil || st.ConnectionState != v1sync.ConnectionState_CONNECTION_STATE_CONNECTED {
			return fmt.Errorf("waiting for host PeerState CONNECTED after re-pair, got %+v", st)
		}
		return nil
	})
	tryConnect(t, ctx, peerClient, knownHostWithToken("", nil))

	// Verify GetPeerSyncStatesStream(subscribe=false) returns the re-paired peer cleanly
	// without context cancellation errors (used by WebUI reloadPeerStates on reconnect).
	h2cClient := newH2CClient()
	defer h2cClient.CloseIdleConnections()
	syncStateClient := v1syncconnect.NewBackrestSyncStateServiceClient(h2cClient, "http://"+peerHostAddr)
	stream, err := syncStateClient.GetPeerSyncStatesStream(ctx, connect.NewRequest(&v1sync.SyncStateStreamRequest{
		Subscribe: false,
	}))
	if err != nil {
		t.Fatalf("GetPeerSyncStatesStream(subscribe=false): %v", err)
	}
	var snapshotPeers []*v1sync.PeerState
	for stream.Receive() {
		snapshotPeers = append(snapshotPeers, stream.Msg())
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("GetPeerSyncStatesStream(subscribe=false) stream error: %v", err)
	}
	_ = stream.Close()
	if !slices.ContainsFunc(snapshotPeers, func(ps *v1sync.PeerState) bool {
		return ps.GetPeerKeyid() == clientKey.Keyid && ps.GetState() == v1sync.ConnectionState_CONNECTION_STATE_CONNECTED
	}) {
		t.Fatalf("expected connected peer %q in sync state snapshot, got %+v", clientKey.Keyid, snapshotPeers)
	}

	// Phase 4: trigger a new OperationBackup on client and verify live progress updates flow cleanly.
	op2 := makeBackupOp(250, 2000, v1.OperationStatus_STATUS_INPROGRESS, "backup-2")
	if err := peerClient.oplog.Add(op2); err != nil {
		t.Fatalf("add op2 after re-pair: %v", err)
	}
	waitForLiveBackupBytes("backup-2", 250, v1.OperationStatus_STATUS_INPROGRESS)

	op2.GetOperationBackup().LastStatus.GetStatus().BytesDone = 1250
	op2.GetOperationBackup().LastStatus.GetStatus().PercentDone = 0.625
	if err := peerClient.oplog.Update(op2); err != nil {
		t.Fatalf("update op2 progress after re-pair: %v", err)
	}
	waitForLiveBackupBytes("backup-2", 1250, v1.OperationStatus_STATUS_INPROGRESS)

	op2.Status = v1.OperationStatus_STATUS_SUCCESS
	op2.UnixTimeEndMs = time.Now().UnixMilli()
	op2.GetOperationBackup().LastStatus.GetStatus().BytesDone = 2000
	op2.GetOperationBackup().LastStatus.GetStatus().PercentDone = 1.0
	if err := peerClient.oplog.Update(op2); err != nil {
		t.Fatalf("finish op2 after re-pair: %v", err)
	}
	waitForLiveBackupBytes("backup-2", 2000, v1.OperationStatus_STATUS_SUCCESS)

	tryExpectOperationsSynced(t, ctx, peerHost, peerClient, oplog.Query{}.SetInstanceID(defaultClientID).SetRepoGUID(repoGUID), "host and client ops should converge after re-pair")
}

func TestNoPairingSecretRejected(t *testing.T) {
	testutil.InstallZapLogger(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	peerHostAddr := testutil.AllocOpenBindAddr(t)
	peerClientAddr := testutil.AllocOpenBindAddr(t)

	// Host has NO pairing tokens and NO authorized clients.
	peerHostConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultHostID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity:          identity1,
			AuthorizedClients: []*v1.Multihost_Peer{},
		},
	}

	// Client tries to connect without any pairing secret.
	peerClientConfig := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: defaultClientID,
		Repos:    []*v1.Repo{},
		Multihost: &v1.Multihost{
			Identity: identity2,
			KnownHosts: []*v1.Multihost_Peer{
				{
					Keyid:       identity1.Keyid,
					InstanceId:  defaultHostID,
					InstanceUrl: fmt.Sprintf("http://%s", peerHostAddr),
				},
			},
		},
	}

	peerHost := newPeerUnderTest(t, peerHostConfig)
	peerClient := newPeerUnderTest(t, peerClientConfig)

	syncCtx, cancelSync := context.WithCancel(ctx)
	var syncWg sync.WaitGroup
	syncWg.Add(2)
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerHost, peerHostAddr) }()
	go func() { defer syncWg.Done(); runSyncAPIWithCtx(syncCtx, peerClient, peerClientAddr) }()
	defer func() {
		cancelSync()
		syncWg.Wait()
	}()

	waitForConnectionState(t, ctx, peerClient, peerClientConfig.Multihost.KnownHosts[0], v1sync.ConnectionState_CONNECTION_STATE_ERROR_AUTH)
}
