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

func setupDockerHookTest(t *testing.T, state *fakeHookDockerServer) *dockerLifecycleHandler {
	t.Helper()
	srv := httptest.NewServer(state.handler())
	t.Cleanup(srv.Close)
	client := docker.NewClientWithHTTP(srv.Client(), srv.URL)
	return NewDockerLifecycleHandler(client).(*dockerLifecycleHandler)
}

func TestDockerHookReadOnlySocketError(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"pg": {id: "id-pg", name: "pg", running: true},
		},
		forbidAll: true,
	}
	lh := setupDockerHookTest(t, state)

	_, err := lh.enter(context.Background(), EdgeEvent{
		Scope: v1.Hook_SCOPE_TASK_BACKUP,
		Edge:  v1.Hook_EDGE_ENTER,
		Vars:  tasks.HookVars{Plan: &v1.Plan{Id: "p-ro"}},
	}, &v1.Hook{
		Action: &v1.Hook_ActionDockerLifecycle{
			ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
				Mode:       v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
				Containers: []string{"pg"},
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "read-write Docker socket") {
		t.Fatalf("expected actionable read-write socket error, got %v", err)
	}
}

func TestDockerLifecycleHandlerModes(t *testing.T) {
	t.Run("stop and restart only affected vs all", func(t *testing.T) {
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"pg":     {id: "id-pg", name: "pg", running: true},
				"redis":  {id: "id-redis", name: "redis", running: true},
				"worker": {id: "id-worker", name: "worker", running: false},
			},
		}
		lh := setupDockerHookTest(t, state)
		plan := &v1.Plan{
			Id: "p1",
			Docker: &v1.DockerPlanConfig{
				Containers: []*v1.DockerContainerTarget{
					{ContainerName: "pg"},
					{ContainerName: "redis"},
					{ContainerName: "worker"},
				},
			},
		}
		hookAffected := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					OnlyRestoreAffected: true,
				},
			},
		}
		ev := EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_ENTER, Vars: tasks.HookVars{Plan: plan}}
		st, err := lh.enter(context.Background(), ev, hookAffected)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if state.containers["pg"].running || state.containers["redis"].running {
			t.Fatal("expected pg and redis stopped")
		}
		if err := lh.exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_EXIT, Vars: tasks.HookVars{Plan: plan}}, hookAffected, st); err != nil {
			t.Fatalf("Exit: %v", err)
		}
		if !state.containers["pg"].running || !state.containers["redis"].running || state.containers["worker"].running {
			t.Fatalf("unexpected container states: pg=%v redis=%v worker=%v",
				state.containers["pg"].running, state.containers["redis"].running, state.containers["worker"].running)
		}
		state.mu.Lock()
		calls := slices.Clone(state.calls)
		state.mu.Unlock()
		if slices.Index(calls, "POST /containers/redis/start") > slices.Index(calls, "POST /containers/pg/start") {
			t.Fatalf("expected reverse restart order (redis before pg), calls=%v", calls)
		}

		// OnlyRestoreAffected=false restarts all targets including previously stopped worker.
		hookAll := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					OnlyRestoreAffected: false,
				},
			},
		}
		stAll, err := lh.enter(context.Background(), ev, hookAll)
		if err != nil {
			t.Fatalf("Enter(all): %v", err)
		}
		if err := lh.exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_EXIT, Vars: tasks.HookVars{Plan: plan}}, hookAll, stAll); err != nil {
			t.Fatalf("Exit(all): %v", err)
		}
		if !state.containers["worker"].running {
			t.Fatal("expected worker started when OnlyRestoreAffected=false")
		}
	})

	t.Run("pause and unpause only affected vs all", func(t *testing.T) {
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"db":  {id: "id-db", name: "db", running: true, paused: false},
				"off": {id: "id-off", name: "off", running: false, paused: false},
			},
		}
		lh := setupDockerHookTest(t, state)
		hook := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE,
					Containers:          []string{"db", "off"},
					OnlyRestoreAffected: true,
				},
			},
		}
		ev := EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER, Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}
		st, err := lh.enter(context.Background(), ev, hook)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if !state.containers["db"].paused || state.containers["off"].paused {
			t.Fatalf("unexpected pause state: db=%+v off=%+v", state.containers["db"], state.containers["off"])
		}
		if err := lh.exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hook, st); err != nil {
			t.Fatalf("Exit: %v", err)
		}
		if state.containers["db"].paused {
			t.Fatal("expected db unpaused")
		}

		// OnlyRestoreAffected=false unpauses paused targets without affecting non-paused ones.
		state.containers["db"].paused = true
		hookAll := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE,
					Containers:          []string{"db", "off"},
					OnlyRestoreAffected: false,
				},
			},
		}
		if err := lh.exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hookAll, dockerLifecycleState{}); err != nil {
			t.Fatalf("Exit(all): %v", err)
		}
		if state.containers["db"].paused {
			t.Fatal("expected db unpaused when OnlyRestoreAffected=false")
		}
	})

	t.Run("start and stop enforces self-container guard on exit", func(t *testing.T) {
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"sidecar":  {id: "id-sidecar", name: "sidecar", running: false},
				"already":  {id: "id-already", name: "already", running: true},
				"backrest": {id: "id-backrest", name: "backrest", running: true},
			},
		}
		lh := setupDockerHookTest(t, state)
		lh.isSelf = func(insp docker.ContainerInspect) bool {
			return insp.ID == "id-backrest"
		}
		hook := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_START_AND_STOP,
					Containers:          []string{"sidecar", "already", "backrest"},
					OnlyRestoreAffected: true,
				},
			},
		}
		ev := EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER, Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}
		st, err := lh.enter(context.Background(), ev, hook)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if !state.containers["sidecar"].running {
			t.Fatal("expected sidecar started")
		}
		if err := lh.exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hook, st); err != nil {
			t.Fatalf("Exit: %v", err)
		}
		if state.containers["sidecar"].running {
			t.Fatal("expected sidecar stopped on exit")
		}
		if !state.containers["already"].running {
			t.Fatal("expected already-running container untouched when OnlyRestoreAffected=true")
		}

		// Even with OnlyRestoreAffected=false, backrest self container must NOT be stopped on Exit.
		var logs bytes.Buffer
		hookAll := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_START_AND_STOP,
					Containers:          []string{"backrest"},
					OnlyRestoreAffected: false,
				},
			},
		}
		if err := lh.exit(logging.ContextWithWriter(context.Background(), &logs), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hookAll, dockerLifecycleState{}); err != nil {
			t.Fatalf("Exit(self): %v", err)
		}
		if !state.containers["backrest"].running {
			t.Fatal("backrest self container must remain running on MODE_START_AND_STOP exit")
		}
		if !strings.Contains(logs.String(), "refusing to stop Backrest's own container") {
			t.Fatalf("expected self-stop warning log, got %q", logs.String())
		}
	})

	t.Run("self-container guard on stop and pause enter", func(t *testing.T) {
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"backrest": {id: "id-backrest", name: "backrest", running: true},
				"pg":       {id: "id-pg", name: "pg", running: true},
			},
		}
		lh := setupDockerHookTest(t, state)
		lh.isSelf = func(insp docker.ContainerInspect) bool {
			return insp.ID == "id-backrest"
		}
		var stopLogs bytes.Buffer
		stopHook := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					Containers:          []string{"backrest", "pg"},
					OnlyRestoreAffected: true,
				},
			},
		}
		st, err := lh.enter(logging.ContextWithWriter(context.Background(), &stopLogs), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, stopHook)
		if err != nil {
			t.Fatalf("STOP Enter: %v", err)
		}
		if !state.containers["backrest"].running || state.containers["pg"].running {
			t.Fatal("expected backrest running and pg stopped")
		}
		if !strings.Contains(stopLogs.String(), "refusing to stop Backrest's own container") {
			t.Fatalf("expected self-stop warning log, got %q", stopLogs.String())
		}
		if err := lh.exit(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, stopHook, st); err != nil {
			t.Fatalf("STOP Exit: %v", err)
		}

		var pauseLogs bytes.Buffer
		pauseHook := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE,
					Containers:          []string{"backrest", "pg"},
					OnlyRestoreAffected: true,
				},
			},
		}
		pst, err := lh.enter(logging.ContextWithWriter(context.Background(), &pauseLogs), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, pauseHook)
		if err != nil {
			t.Fatalf("PAUSE Enter: %v", err)
		}
		if state.containers["backrest"].paused || !state.containers["pg"].paused {
			t.Fatal("expected backrest unpaused and pg paused")
		}
		if !strings.Contains(pauseLogs.String(), "refusing to pause Backrest's own container") {
			t.Fatalf("expected self-pause warning log, got %q", pauseLogs.String())
		}
		if err := lh.exit(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, pauseHook, pst); err != nil {
			t.Fatalf("PAUSE Exit: %v", err)
		}
	})
}

func TestDockerLifecycleRollbackWithCancelledCtxAndPausedSkip(t *testing.T) {
	t.Run("cancelled ctx mid-batch rolls back already stopped container", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"first":  {id: "id-1", name: "first", running: true},
				"second": {id: "id-2", name: "second", running: true},
			},
			onStop: func(name string, rctx context.Context) {
				if name == "second" {
					cancel()
					<-rctx.Done()
				}
			},
		}
		h := setupDockerHookTest(t, s)
		hk := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					Containers:          []string{"first", "second"},
					OnlyRestoreAffected: true,
				},
			},
		}
		if _, err := h.enter(ctx, EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p-c"}}}, hk); !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v, want context.Canceled", err)
		}
		if !s.containers["first"].running {
			t.Fatal("expected rollback to restart 'first' despite cancelled ctx")
		}
	})

	t.Run("failed rollback error is returned alongside primary error", func(t *testing.T) {
		s := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"first":  {id: "id-1", name: "first", running: true},
				"second": {id: "id-2", name: "second", running: true},
			},
			failStopFor:  "second",
			failStartFor: "first",
		}
		h := setupDockerHookTest(t, s)
		hk := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					Containers:          []string{"first", "second"},
					OnlyRestoreAffected: true,
				},
			},
		}
		_, err := h.enter(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p-rb"}}}, hk)
		if err == nil || !strings.Contains(err.Error(), "rollback STOP") || s.containers["first"].running {
			t.Fatalf("err=%v running=%v, want rollback STOP with first stopped", err, s.containers["first"].running)
		}
	})

	t.Run("MODE_STOP_AND_RESTART skips paused containers and Validate rejects unknown mode", func(t *testing.T) {
		s := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"paused-app": {id: "id-p", name: "paused-app", running: true, paused: true},
				"live-app":   {id: "id-l", name: "live-app", running: true},
			},
		}
		h := setupDockerHookTest(t, s)
		hk := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					Containers:          []string{"paused-app", "live-app"},
					OnlyRestoreAffected: true,
				},
			},
		}
		st, err := h.enter(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p-skip"}}}, hk)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if !s.containers["paused-app"].running || !s.containers["paused-app"].paused || s.containers["live-app"].running {
			t.Fatalf("unexpected paused/live states: %+v %+v", s.containers["paused-app"], s.containers["live-app"])
		}
		if !slices.Equal(st.Affected, []string{"live-app"}) {
			t.Fatalf("affected = %v, want [live-app]", st.Affected)
		}
		badMode := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_Mode(99)},
			},
		}
		if err := h.Validate(badMode); err == nil {
			t.Fatal("expected Validate to reject unknown mode 99")
		}
	})

	t.Run("MODE_STOP_AND_RESTART exit skips missing and already-running containers", func(t *testing.T) {
		s := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"already": {id: "id-a", name: "already", running: true},
				"stopped": {id: "id-s", name: "stopped", running: false},
			},
		}
		h := setupDockerHookTest(t, s)
		hk := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					Containers:          []string{"missing", "already", "stopped"},
					OnlyRestoreAffected: true,
				},
			},
		}
		if err := h.exit(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p-exit"}}}, hk, dockerLifecycleState{Affected: []string{"missing", "already", "stopped"}}); err != nil {
			t.Fatalf("Exit: %v", err)
		}
		if !s.containers["stopped"].running {
			t.Fatal("expected stopped container restarted")
		}
	})
}

func TestDockerLifecycleBindingOnErrorIgnoreSkipsTeardown(t *testing.T) {
	s := &fakeHookDockerServer{
		containers:  map[string]*hookTestContainer{"db": {id: "id-db", name: "db", running: true}},
		failStopFor: "db",
	}
	h := setupDockerHookTest(t, s)
	hk := &v1.Hook{
		Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
		OnError:  v1.Hook_ON_ERROR_IGNORE,
		Action: &v1.Hook_ActionDockerLifecycle{
			ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
				Mode:                v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
				Containers:          []string{"db"},
				OnlyRestoreAffected: true,
			},
		},
	}
	bound := h.Bind(hk, hk.Triggers)
	if len(bound.Triggers) != 1 || !slices.Equal(bound.Triggers[0].Edges, []v1.Hook_Edge{v1.Hook_EDGE_ENTER}) {
		t.Fatalf("triggers = %v, want [EDGE_ENTER]", bound.Triggers)
	}
	ops := &testOpRunner{}
	vars := tasks.HookVars{Plan: &v1.Plan{Id: "p-ignore"}}
	if err := bound.Binding.OnEdge(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_ENTER, Vars: vars}, ops); err == nil {
		t.Fatal("OnEdge with failing stop returned nil, want raw error from OpRunner")
	}
	if err := bound.Binding.Teardown(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_EXIT, Vars: vars}, ops); err != nil {
		t.Fatalf("Teardown returned %v, want nil", err)
	}
	if !slices.Equal(ops.edges, []v1.Hook_Edge{v1.Hook_EDGE_ENTER}) {
		t.Fatalf("ops.edges = %v, want [EDGE_ENTER] (failed enter must not arm teardown)", ops.edges)
	}
}

func TestDockerLifecycleNoDoubleLogging(t *testing.T) {
	var buf bytes.Buffer
	ctx := logging.ContextWithWriter(context.Background(), &buf)
	ctx = logging.ContextWithLogger(ctx, logging.Logger(ctx, "[tasklog] "))
	logf := newDockerLogf(ctx, "plan1")
	logf("stopping container %q", "db")
	if got := strings.Count(buf.String(), "[docker-hook] stopping container"); got != 1 {
		t.Fatalf("expected docker log line once, got %d in:\n%s", got, buf.String())
	}
}
