package syncapi

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1sync"
	"github.com/garethgeorge/backrest/gen/go/v1sync/v1syncconnect"
)

type BackrestSyncStateHandler struct {
	v1syncconnect.UnimplementedBackrestSyncStateServiceHandler
	mgr *SyncManager
}

var _ v1syncconnect.BackrestSyncStateServiceHandler = &BackrestSyncStateHandler{}

func NewBackrestSyncStateHandler(mgr *SyncManager) *BackrestSyncStateHandler {
	return &BackrestSyncStateHandler{
		mgr: mgr,
	}
}

func (h *BackrestSyncStateHandler) SetRemoteClientConfig(ctx context.Context, req *connect.Request[v1sync.SetRemoteClientConfigRequest]) (*connect.Response[v1sync.SetRemoteClientConfigResponse], error) {
	peerKeyID := req.Msg.GetPeerKeyid()
	if peerKeyID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("peer_keyid is required"))
	}

	handle := h.mgr.GetConnectedPeer(peerKeyID)
	if handle == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("peer %q is not connected", peerKeyID))
	}

	handle.SendSetConfig(&v1sync.SyncStreamItem_SyncActionSetConfig{
		Repos:         req.Msg.GetRepos(),
		Plans:         req.Msg.GetPlans(),
		ReposToDelete: req.Msg.GetReposToDelete(),
		PlansToDelete: req.Msg.GetPlansToDelete(),
	})

	return connect.NewResponse(&v1sync.SetRemoteClientConfigResponse{}), nil
}

func (h *BackrestSyncStateHandler) GetPeerSyncStatesStream(ctx context.Context, req *connect.Request[v1sync.SyncStateStreamRequest], stream *connect.ServerStream[v1sync.PeerState]) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Subscribe to peer state changes only for long-lived streams.
	var onStateChangeChan chan *PeerState
	if req.Msg.Subscribe {
		onStateChangeChan = h.mgr.peerStateManager.OnStateChanged().SubscribeWithCapacity(64)
	}

	messagesToSend := make(chan *v1sync.PeerState, 100) // Buffered channel to allow sending items without blocking

	sendAllInList := func(peers []*v1.Multihost_Peer) {
		for _, peerState := range peers {
			state := h.mgr.peerStateManager.GetPeerState(peerState.Keyid)
			if state == nil {
				continue // Skip if the peer state is not found
			}
			select {
			case messagesToSend <- peerStateToProto(state):
			case <-ctx.Done():
				return
			}
		}
	}

	sendAll := func(config *v1.Config) {
		sendAllInList(config.GetMultihost().GetKnownHosts())
		sendAllInList(config.GetMultihost().GetAuthorizedClients())
	}

	// Start a goroutine to listen for state changes and send them to the stream
	go func() {
		if onStateChangeChan != nil {
			defer h.mgr.peerStateManager.OnStateChanged().Unsubscribe(onStateChangeChan)
		}

		config, err := h.mgr.configMgr.Get()
		if err != nil {
			cancel(err)
			return
		}

		// Send initial states for all known hosts and authorized clients
		sendAll(config)

		if !req.Msg.Subscribe {
			close(messagesToSend)
			return
		}

		for {
			select {
			case <-ctx.Done():
				return // Exit the goroutine if the context is done

			case peerState, ok := <-onStateChangeChan:
				if !ok {
					return // Channel closed, exit the goroutine
				}

				select {
				case messagesToSend <- peerStateToProto(peerState):
				default:
					// If the channel is full, wait for 100 milliseconds before cancelling
					select {
					case messagesToSend <- peerStateToProto(peerState):
					case <-time.After(100 * time.Millisecond):
						cancel(nil)
						return
					case <-ctx.Done():
						return
					}
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-messagesToSend:
			if !ok {
				if err := ctx.Err(); err != nil {
					return err
				}
				return nil
			}
			if err := stream.Send(item); err != nil {
				return connect.NewError(connect.CodeInternal, err)
			}
		}
	}
}
