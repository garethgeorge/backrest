package syncapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/internal/api/syncapi/permissions"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// connectedPeerHandle represents a connected peer's stream and metadata.
// It allows the API layer to send messages to a specific connected peer.
type connectedPeerHandle struct {
	stream      *bidiSyncCommandStream
	peer        *v1.Multihost_Peer
	permissions *permissions.PermissionSet
	seq         uint64
}

// SendSetConfig sends a SyncActionSetConfig message to the connected peer.
func (h *connectedPeerHandle) SendSetConfig(setConfig *v1sync.SyncStreamItem_SyncActionSetConfig) {
	h.stream.Send(&v1sync.SyncStreamItem{
		Action: &v1sync.SyncStreamItem_SetConfig{
			SetConfig: setConfig,
		},
	})
}

type SyncManager struct {
	configMgr    *config.ConfigManager
	orchestrator *orchestrator.Orchestrator
	oplog        *oplog.OpLog

	// mutable properties
	mu sync.Mutex

	snapshot *syncConfigSnapshot // the current snapshot of the sync context, protected by mu

	syncClientRetryDelay    time.Duration // the default retry delay for sync clients, protected by mu
	syncDialTimeout         time.Duration
	syncTLSHandshakeTimeout time.Duration
	syncHandshakeTimeout    time.Duration
	syncWriteByteTimeout    time.Duration
	syncTLSConfig           *tls.Config // optional override used by tests for custom TLS roots

	syncClients map[string]*SyncClient // current sync clients, protected by mu

	// connectedPeers tracks connected authorized client peers by key ID.
	// This allows the API layer to send messages to specific connected peers.
	connectedPeers map[string]*connectedPeerHandle

	// serverPeerStateMu serializes server-side (connectedPeers + PeerState)
	// transitions and tracks monotonic per-peer session generations so an
	// exiting displaced session cannot overwrite a newer session's PeerState.
	// Never acquire while holding mu.
	serverPeerStateMu sync.Mutex
	serverPeerSeq     map[string]uint64

	peerStateManager PeerStateManager
}

func NewSyncManager(configMgr *config.ConfigManager, oplog *oplog.OpLog, orchestrator *orchestrator.Orchestrator, peerStateManager PeerStateManager) *SyncManager {
	// Fetch the config, and mark all sync clients and known hosts as disconnected (but preserve other fields).
	config, err := configMgr.Get()
	if err == nil {
		for _, knownHostPeer := range config.GetMultihost().GetKnownHosts() {
			state := peerStateManager.GetPeerState(knownHostPeer.Keyid).Clone()
			if state == nil {
				state = newPeerState(knownHostPeer.InstanceId, knownHostPeer.Keyid)
			}
			state.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
			state.ConnectionStateMessage = "disconnected"
			peerStateManager.SetPeerState(knownHostPeer.Keyid, state)
		}
		for _, authorizedClient := range config.GetMultihost().GetAuthorizedClients() {
			state := peerStateManager.GetPeerState(authorizedClient.Keyid).Clone()
			if state == nil {
				state = newPeerState(authorizedClient.InstanceId, authorizedClient.Keyid)
			}
			state.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_DISCONNECTED
			state.ConnectionStateMessage = "disconnected"
			peerStateManager.SetPeerState(authorizedClient.Keyid, state)
		}
	} else {
		zap.S().Errorf("syncmanager failed to get initial config: %v", err)
	}
	return &SyncManager{
		configMgr:    configMgr,
		orchestrator: orchestrator,
		oplog:        oplog,

		syncClientRetryDelay:    60 * time.Second,
		syncDialTimeout:         defaultSyncDialTimeout,
		syncTLSHandshakeTimeout: defaultSyncTLSHandshakeTimeout,
		syncHandshakeTimeout:    defaultSyncHandshakeTimeout,
		syncWriteByteTimeout:    defaultSyncWriteByteTimeout,
		syncClients:             make(map[string]*SyncClient),
		connectedPeers:          make(map[string]*connectedPeerHandle),
		serverPeerSeq:           make(map[string]uint64),

		peerStateManager: peerStateManager,
	}
}

// GetSyncClients returns a copy of the sync clients map. This makes the map safe to read from concurrently.
func (m *SyncManager) GetSyncClients() map[string]*SyncClient {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.syncClients)
}

// RunSync watches configuration changes and manages SyncClient goroutines for
// configured peers until ctx is cancelled.
func (m *SyncManager) RunSync(ctx context.Context) {
	var syncWg sync.WaitGroup
	var cancelLastSync context.CancelFunc

	stopSync := func() {
		if cancelLastSync != nil {
			cancelLastSync()
			zap.L().Info("syncmanager stopping existing sync goroutines")
			syncWg.Wait()
			cancelLastSync = nil
		}
	}

	// Buffer capacity 1 coalesces wakeups so a config update emitted while
	// restartSyncIfChanged / stopSync is busy is never dropped.
	configWatchCh := m.configMgr.OnChange.SubscribeWithCapacity(1)
	defer m.configMgr.OnChange.Unsubscribe(configWatchCh)
	defer func() {
		stopSync()
		zap.L().Info("syncmanager exited")
	}()

	startSync := func(config *v1.Config) {
		if cancelLastSync != nil {
			zap.L().Info("syncmanager applying new config, waiting for existing sync goroutines to exit")
			stopSync()
		} else {
			zap.L().Info("syncmanager applying new config, starting sync goroutines")
		}

		snapshot, ok := m.setSyncConfigSnapshot(config)
		if !ok {
			return
		}

		// Past this point, determine if sync clients are configured and start threads for any.
		if len(config.Multihost.GetKnownHosts()) == 0 {
			zap.L().Info("syncmanager no known host peers declared, sync client exiting early")
			return
		}

		syncCtx, cancel := context.WithCancel(ctx)
		cancelLastSync = cancel

		zap.S().Infof("sync using identity %v, spawning goroutines for %d known peers",
			config.Multihost.GetIdentity().GetKeyid(), len(config.Multihost.GetKnownHosts()))
		for _, knownHostPeer := range config.Multihost.KnownHosts {
			if knownHostPeer.InstanceId == "" {
				continue
			}

			zap.S().Debugf("syncmanager starting sync goroutine with peer %q", knownHostPeer.InstanceId)
			if err := m.runSyncWithPeerInternal(syncCtx, snapshot, config, knownHostPeer, &syncWg); err != nil {
				zap.S().Errorf("syncmanager error starting client for peer %q: %v", knownHostPeer.InstanceId, err)
			}
		}
	}

	// lastConfig tracks the config that sync is currently running with.
	// We only restart sync when the config changes in a meaningful way
	// (i.e. ignoring the Modno field which increments on every write).
	var lastConfig *v1.Config

	syncConfigEqual := func(oldCfg, newCfg *v1.Config) bool {
		if oldCfg == nil || newCfg == nil {
			return oldCfg == newCfg
		}
		// Compare ignoring Modno (which increments on every config write) and
		// one-time pairing secret clearing (non-empty -> "") on known hosts so
		// completing pairing does not tear down the active sync stream.
		oc := proto.Clone(oldCfg).(*v1.Config)
		nc := proto.Clone(newCfg).(*v1.Config)
		oc.Modno = 0
		nc.Modno = 0
		for _, newKH := range nc.GetMultihost().GetKnownHosts() {
			if newKH.GetInitialPairingSecret() != "" {
				continue
			}
			for _, oldKH := range oc.GetMultihost().GetKnownHosts() {
				if oldKH.GetKeyid() == newKH.GetKeyid() && oldKH.GetInitialPairingSecret() != "" {
					oldKH.InitialPairingSecret = ""
				}
			}
		}
		return proto.Equal(oc, nc)
	}

	restartSyncIfChanged := func() {
		config, err := m.configMgr.Get()
		if err != nil {
			zap.S().Errorf("syncmanager failed to refresh config with latest changes so sync is stopped: %v", err)
			return
		}
		if syncConfigEqual(lastConfig, config) {
			lastConfig = proto.Clone(config).(*v1.Config)
			zap.L().Debug("syncmanager config changed but sync-relevant config is unchanged, skipping restart")
			return
		}
		lastConfig = proto.Clone(config).(*v1.Config)
		startSync(config)
	}

	restartSyncIfChanged()

	// Clock jump detection: if the ticker fires much later than expected
	// (e.g. after system sleep), force a reconnect to recover dead streams.
	clockJumpInterval := 1 * time.Minute
	clockJumpGrace := 30 * time.Second
	clockJumpTicker := time.NewTicker(clockJumpInterval)
	defer clockJumpTicker.Stop()
	lastTickTime := time.Now()

	for {
		select {
		case <-ctx.Done():
			return
		case <-configWatchCh:
			restartSyncIfChanged()
		case <-clockJumpTicker.C:
			delta := time.Since(lastTickTime) - clockJumpInterval
			lastTickTime = time.Now()
			if delta < 0 {
				delta = -delta
			}
			if delta > clockJumpGrace {
				zap.S().Warnf("syncmanager detected clock jump of %v, forcing reconnection", delta)
				config, err := m.configMgr.Get()
				if err != nil {
					zap.S().Errorf("syncmanager failed to get config after clock jump: %v", err)
					continue
				}
				startSync(config)
			}
		}
	}
}

// runSyncWithPeerInternal starts the sync process with a single peer. It spawns a goroutine tracked
// by wg that will return when the context is canceled. Errors can only be returned upfront.
func (m *SyncManager) runSyncWithPeerInternal(ctx context.Context, snapshot syncConfigSnapshot, config *v1.Config, knownHostPeer *v1.Multihost_Peer, wg *sync.WaitGroup) error {
	if config.Instance == "" {
		return errors.New("local instance must set instance name before peersync can be enabled")
	} else if config.Multihost == nil {
		return errors.New("multihost config must be set before peersync can be enabled")
	}

	newClient, err := NewSyncClient(m, snapshot, knownHostPeer, m.oplog)
	if err != nil {
		if knownHostPeer.GetKeyid() != "" {
			state := m.peerStateManager.GetPeerState(knownHostPeer.Keyid).Clone()
			if state == nil {
				state = newPeerState(knownHostPeer.InstanceId, knownHostPeer.Keyid)
			}
			state.ConnectionState = v1sync.ConnectionState_CONNECTION_STATE_ERROR_INTERNAL
			state.ConnectionStateMessage = err.Error()
			state.LastHeartbeat = time.Now()
			m.peerStateManager.SetPeerState(knownHostPeer.Keyid, state)
		}
		return fmt.Errorf("creating sync client: %w", err)
	}
	m.mu.Lock()
	m.syncClients[knownHostPeer.Keyid] = newClient
	m.mu.Unlock()

	wg.Add(1)
	go func() {
		defer wg.Done()
		newClient.RunSync(ctx)
		m.mu.Lock()
		// Only remove the entry if it still points at us. On reconfiguration the new
		// client may have already inserted itself under the same key; deleting blindly
		// would wipe the replacement.
		if m.syncClients[knownHostPeer.Keyid] == newClient {
			delete(m.syncClients, knownHostPeer.Keyid)
		}
		m.mu.Unlock()
	}()

	return nil
}

// registerConnectedPeer registers a connected peer's stream handle, atomically
// swapping out any existing handle under the same key. Returns the displaced
// handle (or nil if none) so the caller can terminate the old session.
func (m *SyncManager) registerConnectedPeer(keyID string, handle *connectedPeerHandle) *connectedPeerHandle {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.connectedPeers[keyID]
	m.connectedPeers[keyID] = handle
	return prev
}

// unregisterConnectedPeer removes a connected peer's stream handle, but only if
// the entry still points at `handle` (compare-and-swap style). This guards
// against a stale cleanup from a session that was displaced by a newer
// connection wiping out the replacement: if the map entry has already been
// swapped to a newer handle, the delete is a no-op.
func (m *SyncManager) unregisterConnectedPeer(keyID string, handle *connectedPeerHandle) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connectedPeers[keyID] == handle {
		delete(m.connectedPeers, keyID)
	}
}

// GetConnectedPeer returns the handle for a connected peer, or nil if not connected.
func (m *SyncManager) GetConnectedPeer(keyID string) *connectedPeerHandle {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connectedPeers[keyID]
}

// connectServerPeer atomically registers handle as the active session for keyID
// and publishes its initial CONNECTED PeerState. Returns any displaced handle so
// the caller can terminate it after releasing the state lock.
func (m *SyncManager) connectServerPeer(keyID string, handle *connectedPeerHandle, state *PeerState) *connectedPeerHandle {
	m.serverPeerStateMu.Lock()
	defer m.serverPeerStateMu.Unlock()

	if m.serverPeerSeq == nil {
		m.serverPeerSeq = make(map[string]uint64)
	}
	m.serverPeerSeq[keyID]++
	handle.seq = m.serverPeerSeq[keyID]

	prev := m.registerConnectedPeer(keyID, handle)
	if m.peerStateManager != nil && state != nil {
		m.peerStateManager.SetPeerState(keyID, state)
	}
	return prev
}

// disconnectServerPeer publishes a disconnect/error PeerState when a server
// session exits, unless a newer session has already displaced or replaced it.
func (m *SyncManager) disconnectServerPeer(keyID string, handle *connectedPeerHandle, buildState func() *PeerState) {
	m.serverPeerStateMu.Lock()
	defer m.serverPeerStateMu.Unlock()

	if m.GetConnectedPeer(keyID) != nil {
		return
	}
	if handle == nil || m.serverPeerSeq[keyID] != handle.seq {
		return
	}
	if m.peerStateManager != nil {
		if state := buildState(); state != nil {
			m.peerStateManager.SetPeerState(keyID, state)
		}
	}
}

// updateServerPeerState mutates a server peer's PeerState while ensuring an
// already-displaced session cannot overwrite a newer session's state.
func (m *SyncManager) updateServerPeerState(keyID string, handle *connectedPeerHandle, mutate func(*PeerState)) error {
	m.serverPeerStateMu.Lock()
	defer m.serverPeerStateMu.Unlock()

	if handle != nil && (m.serverPeerSeq[keyID] != handle.seq || m.GetConnectedPeer(keyID) != handle) {
		return nil
	}
	if m.peerStateManager == nil {
		return nil
	}
	peerState := m.peerStateManager.GetPeerState(keyID).Clone()
	if peerState == nil {
		return NewSyncErrorInternal(fmt.Errorf("peer state for %q not found", keyID))
	}
	mutate(peerState)
	m.peerStateManager.SetPeerState(keyID, peerState)
	return nil
}

type syncConfigSnapshot struct {
	config      *v1.Config
	identityKey *cryptoutil.PrivateKey // the local instance's identity key, used for signing sync messages
}

func (m *SyncManager) setSyncConfigSnapshot(cfg *v1.Config) (syncConfigSnapshot, bool) {
	if cfg.GetMultihost().GetIdentity() == nil {
		zap.S().Info("syncmanager no identity key configured, sync feature is disabled.")
		m.mu.Lock()
		m.snapshot = nil // Clear the snapshot to indicate sync is disabled
		m.mu.Unlock()
		return syncConfigSnapshot{}, false
	}

	// Pull out configuration from the new config and cache it for sync handler e.g. the config and identity key.
	identityKey, err := cryptoutil.NewPrivateKey(cfg.GetMultihost().GetIdentity())
	if err != nil {
		zap.S().Warnf("syncmanager failed to load local instance identity key, synchandler will reject requests: %v", err)
		m.mu.Lock()
		m.snapshot = nil
		m.mu.Unlock()
		return syncConfigSnapshot{}, false
	}

	snapshot := syncConfigSnapshot{
		config:      cfg,
		identityKey: identityKey,
	}
	m.mu.Lock()
	m.snapshot = &snapshot
	m.mu.Unlock()
	return snapshot, true
}

func (m *SyncManager) getSyncConfigSnapshot() *syncConfigSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.snapshot == nil {
		return nil
	}

	// defensive copy
	copy := *m.snapshot
	return &copy
}
