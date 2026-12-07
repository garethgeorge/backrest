package api

import (
	"context"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"google.golang.org/protobuf/types/known/emptypb"
)

var (
	stateEventCoalesceWindow    = 50 * time.Millisecond
	stateEventKeepAliveInterval = 60 * time.Second
)

// GetStateEvents streams coalesced state-invalidation hints whenever config,
// ephemeral runtime state, peer sync state, or Docker container state changes.
func (s *BackrestHandler) GetStateEvents(ctx context.Context, req *connect.Request[emptypb.Empty], resp *connect.ServerStream[v1.StateEvent]) error {
	var configCh chan struct{}
	if cn, ok := s.config.(config.ChangeNotifier); ok && cn != nil {
		emitter := cn.OnConfigChanged()
		configCh = emitter.SubscribeWithCapacity(1)
		defer emitter.Unsubscribe(configCh)
	}

	var runtimeCh chan struct{}
	if s.orchestrator != nil {
		runtimeCh = s.orchestrator.OnRuntimeStateChange.SubscribeWithCapacity(1)
		defer s.orchestrator.OnRuntimeStateChange.Unsubscribe(runtimeCh)
	}

	var peerCh chan *syncapi.PeerState
	if s.peerStateManager != nil {
		emitter := s.peerStateManager.OnStateChanged()
		peerCh = emitter.SubscribeWithCapacity(1)
		defer emitter.Unsubscribe(peerCh)
	}

	var dockerCh chan struct{}
	if dn, ok := s.dockerProvider.(DockerChangeNotifier); ok && dn != nil {
		emitter := dn.OnContainersChanged()
		dockerCh = emitter.SubscribeWithCapacity(1)
		defer emitter.Unsubscribe(dockerCh)
	}

	// Send initial keep-alive handshake after subscriptions are active so clients
	// know the stream is established and reverse proxies flush headers immediately.
	if err := resp.Send(&v1.StateEvent{}); err != nil {
		return err
	}

	var dirty [v1.StateTopic_STATE_TOPIC_DOCKER_CONTAINERS + 1]bool
	var coalesceTimer *time.Timer
	var coalesceCh <-chan time.Time
	stopCoalesce := func() {
		if coalesceTimer != nil {
			coalesceTimer.Stop()
			coalesceTimer = nil
			coalesceCh = nil
		}
	}
	defer stopCoalesce()

	markDirty := func(topic v1.StateTopic) {
		dirty[topic] = true
		if coalesceTimer == nil {
			coalesceTimer = time.NewTimer(stateEventCoalesceWindow)
			coalesceCh = coalesceTimer.C
		}
	}

	flush := func() error {
		coalesceTimer = nil
		coalesceCh = nil
		var topics []v1.StateTopic
		for _, topic := range []v1.StateTopic{
			v1.StateTopic_STATE_TOPIC_CONFIG,
			v1.StateTopic_STATE_TOPIC_RUNTIME_STATE,
			v1.StateTopic_STATE_TOPIC_PEER_STATES,
			v1.StateTopic_STATE_TOPIC_DOCKER_CONTAINERS,
		} {
			if dirty[topic] {
				dirty[topic] = false
				topics = append(topics, topic)
			}
		}
		if len(topics) == 0 {
			return nil
		}
		return resp.Send(&v1.StateEvent{Invalidated: topics})
	}

	keepAlive := time.NewTicker(stateEventKeepAliveInterval)
	defer keepAlive.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-configCh:
			if !ok {
				configCh = nil
				continue
			}
			markDirty(v1.StateTopic_STATE_TOPIC_CONFIG)
		case _, ok := <-runtimeCh:
			if !ok {
				runtimeCh = nil
				continue
			}
			markDirty(v1.StateTopic_STATE_TOPIC_RUNTIME_STATE)
		case _, ok := <-peerCh:
			if !ok {
				peerCh = nil
				continue
			}
			markDirty(v1.StateTopic_STATE_TOPIC_PEER_STATES)
		case _, ok := <-dockerCh:
			if !ok {
				dockerCh = nil
				continue
			}
			markDirty(v1.StateTopic_STATE_TOPIC_DOCKER_CONTAINERS)
		case <-coalesceCh:
			if err := flush(); err != nil {
				return err
			}
		case <-keepAlive.C:
			if err := resp.Send(&v1.StateEvent{}); err != nil {
				return err
			}
		}
	}
}
