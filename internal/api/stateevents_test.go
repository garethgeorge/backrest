package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

type notifyingDockerProvider struct {
	emitter eventemitter.EventEmitter[struct{}]
}

func (p *notifyingDockerProvider) ListContainers(ctx context.Context, forceRefresh bool) *v1.ListDockerContainersResponse {
	return &v1.ListDockerContainersResponse{Available: true}
}

func (p *notifyingDockerProvider) OnContainersChanged() *eventemitter.EventEmitter[struct{}] {
	return &p.emitter
}

func TestGetStateEventsStream(t *testing.T) {
	// Mutates package-level coalesce interval, so keep non-parallel.
	origCoalesce := stateEventCoalesceWindow
	stateEventCoalesceWindow = 20 * time.Millisecond
	t.Cleanup(func() { stateEventCoalesceWindow = origCoalesce })

	cfgMgr := createConfigManager(&v1.Config{
		Version:  4,
		Instance: "state-events-test",
		Repos: []*v1.Repo{
			{
				Id:       "r1",
				Guid:     strings.Repeat("b", 64),
				Uri:      t.TempDir(),
				Password: "pw",
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "p1",
				Repo:  "r1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
		},
	})
	sut := createSystemUnderTest(t, cfgMgr)
	dockerProv := &notifyingDockerProvider{}
	sut.handler.SetDockerProvider(dockerProv)

	mux := http.NewServeMux()
	mux.Handle(v1connect.NewBackrestHandler(sut.handler))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := v1connect.NewBackrestClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream, err := client.GetStateEvents(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetStateEvents: %v", err)
	}
	defer stream.Close()

	// Expect initial empty handshake event immediately.
	if !stream.Receive() {
		t.Fatalf("expected initial handshake event, err=%v", stream.Err())
	}
	if len(stream.Msg().GetInvalidated()) != 0 {
		t.Fatalf("expected empty initial handshake invalidated list, got %v", stream.Msg().GetInvalidated())
	}

	nextInvalidated := func() []v1.StateTopic {
		t.Helper()
		for stream.Receive() {
			if topics := stream.Msg().GetInvalidated(); len(topics) > 0 {
				return topics
			}
		}
		t.Fatalf("stream ended before receiving invalidated topics: %v", stream.Err())
		return nil
	}

	// Single-topic triggers: config, runtime state (PausePlan), peer states, docker containers.
	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		updated := proto.Clone(c).(*v1.Config)
		updated.Modno++
		return updated, nil
	}); err != nil {
		t.Fatalf("cfgMgr.Transform: %v", err)
	}
	if got := nextInvalidated(); !slices.Equal(got, []v1.StateTopic{v1.StateTopic_STATE_TOPIC_CONFIG}) {
		t.Fatalf("config update: got %v, want [CONFIG]", got)
	}

	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
		PlanId:          "p1",
		DurationSeconds: 300,
	})); err != nil {
		t.Fatalf("PausePlan: %v", err)
	}
	if got := nextInvalidated(); !slices.Equal(got, []v1.StateTopic{v1.StateTopic_STATE_TOPIC_RUNTIME_STATE}) {
		t.Fatalf("PausePlan: got %v, want [RUNTIME_STATE]", got)
	}

	sut.handler.peerStateManager.SetPeerState("peer-k1", &syncapi.PeerState{
		InstanceID: "peer-1",
		KeyID:      "peer-k1",
	})
	if got := nextInvalidated(); !slices.Equal(got, []v1.StateTopic{v1.StateTopic_STATE_TOPIC_PEER_STATES}) {
		t.Fatalf("SetPeerState: got %v, want [PEER_STATES]", got)
	}

	dockerProv.emitter.Emit(struct{}{})
	if got := nextInvalidated(); !slices.Equal(got, []v1.StateTopic{v1.StateTopic_STATE_TOPIC_DOCKER_CONTAINERS}) {
		t.Fatalf("docker emitter: got %v, want [DOCKER_CONTAINERS]", got)
	}

	// Coalesce burst across all 4 topics in a single event with deterministic ascending order.
	if err := cfgMgr.Transform(func(c *v1.Config) (*v1.Config, error) {
		updated := proto.Clone(c).(*v1.Config)
		updated.Modno++
		return updated, nil
	}); err != nil {
		t.Fatalf("cfgMgr.Transform burst: %v", err)
	}
	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
		PlanId:          "p1",
		DurationSeconds: 0,
	})); err != nil {
		t.Fatalf("PausePlan resume burst: %v", err)
	}
	sut.handler.peerStateManager.SetPeerState("peer-k1", &syncapi.PeerState{
		InstanceID: "peer-1",
		KeyID:      "peer-k1",
	})
	dockerProv.emitter.Emit(struct{}{})

	wantAll := []v1.StateTopic{
		v1.StateTopic_STATE_TOPIC_CONFIG,
		v1.StateTopic_STATE_TOPIC_RUNTIME_STATE,
		v1.StateTopic_STATE_TOPIC_PEER_STATES,
		v1.StateTopic_STATE_TOPIC_DOCKER_CONTAINERS,
	}
	var seenAll []v1.StateTopic
	for len(seenAll) < len(wantAll) {
		for _, top := range nextInvalidated() {
			if !slices.Contains(seenAll, top) {
				seenAll = append(seenAll, top)
			}
		}
	}
	slices.Sort(seenAll)
	if !slices.Equal(seenAll, wantAll) {
		t.Fatalf("burst topics: got %v, want %v", seenAll, wantAll)
	}

	cancel()
}

func TestGetStateEventsNilDependencies(t *testing.T) {
	t.Parallel()

	// Handler with non-notifying ConfigStore and nil orchestrator/peerStateManager/dockerProvider.
	h := NewBackrestHandler(&config.MemoryStore{Config: &v1.Config{Instance: "minimal"}}, nil, nil, nil, nil)
	mux := http.NewServeMux()
	mux.Handle(v1connect.NewBackrestHandler(h))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := v1connect.NewBackrestClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	stream, err := client.GetStateEvents(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetStateEvents(minimal): %v", err)
	}
	defer stream.Close()

	if !stream.Receive() {
		t.Fatalf("expected handshake on minimal handler, err=%v", stream.Err())
	}
	if len(stream.Msg().GetInvalidated()) != 0 {
		t.Fatalf("expected empty handshake, got %v", stream.Msg().GetInvalidated())
	}
	cancel()
	for stream.Receive() {
	}
	if err := stream.Err(); err != nil && !errors.Is(err, context.Canceled) && connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("expected clean cancellation error, got %v", err)
	}
}
