package types

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/docker"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

var hookAPIVersionPrefix = regexp.MustCompile(`^/v\d+\.\d+`)

type hookTestContainer struct {
	id      string
	name    string
	running bool
	paused  bool
}

type fakeHookDockerServer struct {
	mu           sync.Mutex
	containers   map[string]*hookTestContainer
	calls        []string
	failStopFor  string
	failStartFor string
	failPauseFor string
	onStop       func(name string, ctx context.Context)
	forbidAll    bool
}

func (s *fakeHookDockerServer) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()

		reqPath := hookAPIVersionPrefix.ReplaceAllString(r.URL.Path, "")
		s.calls = append(s.calls, r.Method+" "+reqPath)
		if s.forbidAll && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"read-only socket"}`))
			return
		}

		rest := strings.TrimPrefix(reqPath, "/containers/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ref, op := parts[0], parts[1]

		var target *hookTestContainer
		for _, c := range s.containers {
			if c.id == ref || c.name == ref {
				target = c
				break
			}
		}
		if target == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		switch op {
		case "json":
			status := "exited"
			if target.running {
				status = "running"
			}
			if target.paused {
				status = "paused"
			}
			_ = json.NewEncoder(w).Encode(docker.ContainerInspect{
				ID:   target.id,
				Name: "/" + target.name,
				State: docker.ContainerState{
					Status:  status,
					Running: target.running,
					Paused:  target.paused,
				},
			})
		case "stop":
			if s.onStop != nil {
				onStop, name := s.onStop, target.name
				s.mu.Unlock()
				onStop(name, r.Context())
				s.mu.Lock()
				if r.Context().Err() != nil {
					return
				}
			}
			if s.failStopFor == target.name {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"stop failed"}`))
				return
			}
			target.running = false
			target.paused = false
			w.WriteHeader(http.StatusNoContent)
		case "start":
			if s.failStartFor == target.name {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"start failed"}`))
				return
			}
			target.running = true
			target.paused = false
			w.WriteHeader(http.StatusNoContent)
		case "pause":
			if s.failPauseFor == target.name {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"pause failed"}`))
				return
			}
			target.paused = true
			w.WriteHeader(http.StatusNoContent)
		case "unpause":
			target.paused = false
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func setupDockerHookTest(t *testing.T, state *fakeHookDockerServer) *dockerHandler {
	t.Helper()
	srv := httptest.NewServer(state.handler())
	t.Cleanup(srv.Close)
	return NewDockerHandler(docker.NewClientWithHTTP(srv.Client(), srv.URL)).(*dockerHandler)
}

func TestDockerHookStopStartPreservesStoppedContainers(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"pg":     {id: "id-pg", name: "pg", running: true},
			"redis":  {id: "id-redis", name: "redis", running: true},
			"worker": {id: "id-worker", name: "worker", running: false},
		},
	}
	handler := setupDockerHookTest(t, state)

	plan := &v1.Plan{
		Id:   "docker-hourly",
		Repo: "r1",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{ContainerName: "pg", AutoSyncMounts: true},
				{ContainerName: "redis", AutoSyncMounts: true},
				{ContainerName: "worker", AutoSyncMounts: true},
			},
		},
	}

	stopHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:             v1.Hook_Docker_ACTION_STOP,
				StopTimeoutSeconds: 15,
			},
		},
	}
	startHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:              v1.Hook_Docker_ACTION_START,
				OnlyRestoreAffected: true,
			},
		},
	}

	ctx := ContextWithFlowID(context.Background(), 42)
	vars := tasks.HookVars{Plan: plan}

	if err := handler.Execute(ctx, stopHook, vars, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
		t.Fatalf("STOP Execute error = %v", err)
	}
	if state.containers["pg"].running || state.containers["redis"].running {
		t.Fatal("expected pg and redis to be stopped")
	}

	// START with OnlyRestoreAffected restarts pg and redis (in reverse order), leaving worker stopped!
	if err := handler.Execute(ctx, startHook, vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
		t.Fatalf("START Execute error = %v", err)
	}
	if !state.containers["pg"].running || !state.containers["redis"].running {
		t.Fatal("expected pg and redis to be restarted")
	}
	if state.containers["worker"].running {
		t.Fatal("expected previously-stopped worker to remain stopped")
	}

	state.mu.Lock()
	calls := slices.Clone(state.calls)
	state.mu.Unlock()
	if slices.Contains(calls, "POST /containers/worker/start") {
		t.Fatalf("worker must never have been started: %v", calls)
	}
	startIdxRedis := slices.Index(calls, "POST /containers/redis/start")
	startIdxPg := slices.Index(calls, "POST /containers/pg/start")
	if startIdxRedis == -1 || startIdxPg == -1 || startIdxRedis > startIdxPg {
		t.Fatalf("expected reverse startup order (redis then pg), calls=%v", calls)
	}

	// Flow state is cleared after pop; a second START is a no-op.
	beforeLen := len(calls)
	if err := handler.Execute(ctx, startHook, vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
		t.Fatalf("second START Execute error = %v", err)
	}
	state.mu.Lock()
	afterLen := len(state.calls)
	state.mu.Unlock()
	if afterLen != beforeLen {
		t.Fatalf("expected second pop START to make 0 HTTP calls, made %d", afterLen-beforeLen)
	}
}

func TestDockerHookPauseUnpauseFlowMemory(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"db":  {id: "id-db", name: "db", running: true, paused: false},
			"off": {id: "id-off", name: "off", running: false, paused: false},
		},
	}
	handler := setupDockerHookTest(t, state)

	pauseHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:     v1.Hook_Docker_ACTION_PAUSE,
				Containers: []string{"db", "off"},
			},
		},
	}
	unpauseHook := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:              v1.Hook_Docker_ACTION_UNPAUSE,
				OnlyRestoreAffected: true,
			},
		},
	}

	ctx := ContextWithFlowID(context.Background(), 99)
	vars := tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}

	if err := handler.Execute(ctx, pauseHook, vars, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
		t.Fatalf("PAUSE error = %v (should skip stopped container)", err)
	}
	if !state.containers["db"].paused || state.containers["off"].paused {
		t.Fatalf("unexpected pause state: db=%+v off=%+v", state.containers["db"], state.containers["off"])
	}

	if err := handler.Execute(ctx, unpauseHook, vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
		t.Fatalf("UNPAUSE error = %v", err)
	}
	if state.containers["db"].paused {
		t.Fatal("expected db to be unpaused")
	}
}

func TestDockerHookRollbackOnMidBatchFailure(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"first":  {id: "id-1", name: "first", running: true},
			"second": {id: "id-2", name: "second", running: true},
		},
		failStopFor:  "second",
		failPauseFor: "second",
	}
	handler := setupDockerHookTest(t, state)

	ctx := ContextWithFlowID(context.Background(), 7)
	vars := tasks.HookVars{
		Plan: &v1.Plan{
			Id: "p-rb",
			Docker: &v1.DockerPlanConfig{
				Containers: []*v1.DockerContainerTarget{
					{ContainerName: "first", AutoSyncMounts: true},
					{ContainerName: "second", AutoSyncMounts: true},
				},
			},
		},
	}

	stopErr := handler.Execute(ctx, &v1.Hook{
		Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
	}, vars, nil, v1.Hook_CONDITION_SNAPSHOT_START)
	if stopErr == nil {
		t.Fatal("expected STOP error for failing second container")
	}
	if !state.containers["first"].running {
		t.Fatal("expected rollback to restart 'first' after 'second' failed to stop")
	}

	pauseErr := handler.Execute(ctx, &v1.Hook{
		Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE}},
	}, vars, nil, v1.Hook_CONDITION_SNAPSHOT_START)
	if pauseErr == nil {
		t.Fatal("expected PAUSE error for failing second container")
	}
	if state.containers["first"].paused {
		t.Fatal("expected rollback to unpause 'first' after 'second' failed to pause")
	}
}

func TestDockerHookReadOnlySocketError(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"pg": {id: "id-pg", name: "pg", running: true},
		},
		forbidAll: true,
	}
	handler := setupDockerHookTest(t, state)

	err := handler.Execute(ContextWithFlowID(context.Background(), 11), &v1.Hook{
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:     v1.Hook_Docker_ACTION_STOP,
				Containers: []string{"pg"},
			},
		},
	}, tasks.HookVars{Plan: &v1.Plan{Id: "p-ro"}}, nil, v1.Hook_CONDITION_SNAPSHOT_START)
	if err == nil || !strings.Contains(err.Error(), "read-write Docker socket") {
		t.Fatalf("expected actionable read-write socket error, got %v", err)
	}
}

func TestDockerHookRefusesToStopOrPauseSelfContainer(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"backrest": {id: "id-backrest", name: "backrest", running: true},
			"pg":       {id: "id-pg", name: "pg", running: true},
		},
	}
	handler := setupDockerHookTest(t, state)
	handler.isSelf = func(insp docker.ContainerInspect) bool {
		return insp.ID == "id-backrest"
	}

	plan := &v1.Plan{
		Id:   "p-self",
		Repo: "r1",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{ContainerName: "backrest", AutoSyncMounts: true},
				{ContainerName: "pg", AutoSyncMounts: true},
			},
		},
	}

	var stopLogs bytes.Buffer
	ctxStop := logging.ContextWithWriter(ContextWithFlowID(context.Background(), 101), &stopLogs)
	if err := handler.Execute(ctxStop, &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
	}, tasks.HookVars{Plan: plan}, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
		t.Fatalf("STOP error = %v", err)
	}

	if !state.containers["backrest"].running {
		t.Fatal("backrest container must remain running")
	}
	if state.containers["pg"].running {
		t.Fatal("pg container should have been stopped")
	}
	if !strings.Contains(stopLogs.String(), "refusing to stop Backrest's own container") {
		t.Fatalf("expected self-stop warning log, got %q", stopLogs.String())
	}

	if err := handler.Execute(ContextWithFlowID(context.Background(), 101), &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
	}, tasks.HookVars{Plan: plan}, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
		t.Fatalf("START error = %v", err)
	}
	if !state.containers["pg"].running {
		t.Fatal("pg should be restarted")
	}

	var pauseLogs bytes.Buffer
	ctxPause := logging.ContextWithWriter(ContextWithFlowID(context.Background(), 102), &pauseLogs)
	if err := handler.Execute(ctxPause, &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE}},
	}, tasks.HookVars{Plan: plan}, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
		t.Fatalf("PAUSE error = %v", err)
	}

	if state.containers["backrest"].paused {
		t.Fatal("backrest container must remain unpaused")
	}
	if !state.containers["pg"].paused {
		t.Fatal("pg container should have been paused")
	}
	if !strings.Contains(pauseLogs.String(), "refusing to pause Backrest's own container") {
		t.Fatalf("expected self-pause warning log, got %q", pauseLogs.String())
	}

	if err := handler.Execute(ContextWithFlowID(context.Background(), 102), &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_UNPAUSE, OnlyRestoreAffected: true}},
	}, tasks.HookVars{Plan: plan}, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
		t.Fatalf("UNPAUSE error = %v", err)
	}
	if state.containers["pg"].paused {
		t.Fatal("pg should be unpaused")
	}

	state.mu.Lock()
	calls := slices.Clone(state.calls)
	state.mu.Unlock()
	for _, forbidden := range []string{
		"POST /containers/id-backrest/stop",
		"POST /containers/id-backrest/pause",
		"POST /containers/backrest/start",
		"POST /containers/backrest/unpause",
	} {
		if slices.Contains(calls, forbidden) {
			t.Fatalf("unexpected call %q on self container: %v", forbidden, calls)
		}
	}
}

func dockerHook(action v1.Hook_Docker_Action, onlyRestore bool, containers ...string) *v1.Hook {
	return &v1.Hook{Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{
		Action: action, OnlyRestoreAffected: onlyRestore, Containers: containers,
	}}}
}

func TestDockerHookRollbackWithCancelledCtxAndFailureRecording(t *testing.T) {
	t.Run("cancelled ctx mid-batch rolls back", func(t *testing.T) {
		ctx, cancel := context.WithCancel(ContextWithFlowID(context.Background(), 201))
		s := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{"first": {id: "id-1", name: "first", running: true}, "second": {id: "id-2", name: "second", running: true}},
			onStop: func(name string, rctx context.Context) {
				if name == "second" {
					cancel()
					<-rctx.Done()
				}
			},
		}
		if err := setupDockerHookTest(t, s).Execute(ctx, dockerHook(v1.Hook_Docker_ACTION_STOP, false, "first", "second"), tasks.HookVars{Plan: &v1.Plan{Id: "p-c"}}, nil, v1.Hook_CONDITION_SNAPSHOT_START); !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v, want context.Canceled", err)
		}
		if !s.containers["first"].running {
			t.Fatal("expected rollback to restart 'first' despite cancelled ctx")
		}
	})
	t.Run("failed rollback retains unrolled container for RollbackFlow", func(t *testing.T) {
		s := &fakeHookDockerServer{
			containers:   map[string]*hookTestContainer{"first": {id: "id-1", name: "first", running: true}, "second": {id: "id-2", name: "second", running: true}},
			failStopFor:  "second",
			failStartFor: "first",
		}
		h := setupDockerHookTest(t, s)
		err := h.Execute(ContextWithFlowID(context.Background(), 202), dockerHook(v1.Hook_Docker_ACTION_STOP, false, "first", "second"), tasks.HookVars{Plan: &v1.Plan{Id: "p-rb"}}, nil, v1.Hook_CONDITION_SNAPSHOT_START)
		if err == nil || !strings.Contains(err.Error(), "rollback STOP") || s.containers["first"].running {
			t.Fatalf("err=%v running=%v, want rollback STOP with first stopped", err, s.containers["first"].running)
		}
		s.failStartFor = ""
		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := h.RollbackFlow(cctx, "p-rb", 202); err != nil || !s.containers["first"].running {
			t.Fatalf("RollbackFlow err=%v running=%v, want nil/true", err, s.containers["first"].running)
		}
	})
}

func TestDockerHookFlowIsolationRetryAndSkipPaused(t *testing.T) {
	s := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"paused-app": {id: "id-p", name: "paused-app", running: true, paused: true},
			"live-app":   {id: "id-l", name: "live-app", running: true},
			"pg":         {id: "id-pg", name: "pg", running: true},
			"redis":      {id: "id-redis", name: "redis", running: true},
			"app":        {id: "id-app", name: "app", running: true},
			"sidecar":    {id: "id-sidecar", name: "sidecar", running: true},
			"stopped-db": {id: "id-s", name: "stopped-db", running: true},
			"paused-db":  {id: "id-pdb", name: "paused-db", running: true},
		},
		failStartFor: "pg",
	}
	h := setupDockerHookTest(t, s)
	vars := tasks.HookVars{Plan: &v1.Plan{Id: "p-flow", Docker: &v1.DockerPlanConfig{Containers: []*v1.DockerContainerTarget{{ContainerName: "app"}}}}}
	ctx := ContextWithFlowID(context.Background(), 301)
	if err := h.Execute(ctx, dockerHook(v1.Hook_Docker_ACTION_STOP, false, "paused-app", "live-app", "pg", "redis"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
		t.Fatalf("STOP error = %v", err)
	}
	if !s.containers["paused-app"].running || !s.containers["paused-app"].paused || s.containers["live-app"].running {
		t.Fatalf("unexpected paused/live states: %+v %+v", s.containers["paused-app"], s.containers["live-app"])
	}
	if err := h.Execute(ctx, dockerHook(v1.Hook_Docker_ACTION_START, true, "redis"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil || !s.containers["redis"].running || s.containers["pg"].running {
		t.Fatalf("target START err=%v redis=%v pg=%v", err, s.containers["redis"].running, s.containers["pg"].running)
	}
	if err := h.Execute(ctx, dockerHook(v1.Hook_Docker_ACTION_START, true, "pg"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err == nil {
		t.Fatal("expected START pg to fail")
	}
	s.failStartFor = ""
	if err := h.Execute(ctx, dockerHook(v1.Hook_Docker_ACTION_START, true, "pg"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil || !s.containers["pg"].running {
		t.Fatalf("retry START pg err=%v running=%v", err, s.containers["pg"].running)
	}
	s.containers["pg"].running = false
	if err := h.Execute(context.Background(), dockerHook(v1.Hook_Docker_ACTION_START, true, "pg"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil || s.containers["pg"].running {
		t.Fatalf("flowID=0 START err=%v running=%v", err, s.containers["pg"].running)
	}
	ctxSide := ContextWithFlowID(context.Background(), 302)
	if err := h.Execute(ctxSide, dockerHook(v1.Hook_Docker_ACTION_STOP, false, "sidecar"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
		t.Fatalf("STOP sidecar error = %v", err)
	}
	if err := h.Execute(ctxSide, dockerHook(v1.Hook_Docker_ACTION_START, true), vars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil || !s.containers["sidecar"].running {
		t.Fatalf("empty-Containers START sidecar err=%v running=%v", err, s.containers["sidecar"].running)
	}
	ctxRB := ContextWithFlowID(context.Background(), 303)
	_ = h.Execute(ctxRB, dockerHook(v1.Hook_Docker_ACTION_STOP, false, "stopped-db"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_START)
	_ = h.Execute(ctxRB, dockerHook(v1.Hook_Docker_ACTION_PAUSE, false, "paused-db"), vars, nil, v1.Hook_CONDITION_SNAPSHOT_START)
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.RollbackFlow(cctx, "p-flow", 303); err != nil || !s.containers["stopped-db"].running || s.containers["paused-db"].paused {
		t.Fatalf("RollbackFlow err=%v stopped=%+v paused=%+v", err, s.containers["stopped-db"], s.containers["paused-db"])
	}
}
