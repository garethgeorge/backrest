package types

import (
	"bytes"
	"context"
	"encoding/json"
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
	failPauseFor string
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
			if s.failStopFor == target.name {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"stop failed"}`))
				return
			}
			target.running = false
			target.paused = false
			w.WriteHeader(http.StatusNoContent)
		case "start":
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

func setupDockerHookTest(t *testing.T, state *fakeHookDockerServer) (*dockerHandler, *dockerLifecycleHandler) {
	t.Helper()
	srv := httptest.NewServer(state.handler())
	t.Cleanup(srv.Close)
	client := docker.NewClientWithHTTP(srv.Client(), srv.URL)
	return NewDockerHandler(client).(*dockerHandler), NewDockerLifecycleHandler(client).(*dockerLifecycleHandler)
}

func TestDockerHookStopStartPreservesStoppedContainers(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"pg":     {id: "id-pg", name: "pg", running: true},
			"redis":  {id: "id-redis", name: "redis", running: true},
			"worker": {id: "id-worker", name: "worker", running: false},
		},
	}
	handler, _ := setupDockerHookTest(t, state)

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

	dockerState := &LegacyDockerFlowState{}
	ctx := context.Background()
	vars := tasks.HookVars{Plan: plan}

	if err := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, stopHook); err != nil {
		t.Fatalf("STOP Execute error = %v", err)
	}
	if state.containers["pg"].running || state.containers["redis"].running {
		t.Fatal("expected pg and redis to be stopped")
	}

	// START with OnlyRestoreAffected restarts pg and redis (in reverse order), leaving worker stopped!
	if err := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_EXIT,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, startHook); err != nil {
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
	if err := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_EXIT,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, startHook); err != nil {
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
	handler, _ := setupDockerHookTest(t, state)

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

	dockerState := &LegacyDockerFlowState{}
	ctx := context.Background()
	vars := tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}

	if err := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, pauseHook); err != nil {
		t.Fatalf("PAUSE error = %v (should skip stopped container)", err)
	}
	if !state.containers["db"].paused || state.containers["off"].paused {
		t.Fatalf("unexpected pause state: db=%+v off=%+v", state.containers["db"], state.containers["off"])
	}

	if err := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_EXIT,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, unpauseHook); err != nil {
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
	handler, _ := setupDockerHookTest(t, state)

	dockerState := &LegacyDockerFlowState{}
	ctx := context.Background()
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

	stopErr := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, &v1.Hook{
		Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
	})
	if stopErr == nil {
		t.Fatal("expected STOP error for failing second container")
	}
	if !state.containers["first"].running {
		t.Fatal("expected rollback to restart 'first' after 'second' failed to stop")
	}

	pauseErr := handler.Execute(ctx, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              vars,
		LegacyDockerState: dockerState,
	}, &v1.Hook{
		Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE}},
	})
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
	handler, _ := setupDockerHookTest(t, state)

	err := handler.Execute(context.Background(), EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              tasks.HookVars{Plan: &v1.Plan{Id: "p-ro"}},
		LegacyDockerState: &LegacyDockerFlowState{},
	}, &v1.Hook{
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:     v1.Hook_Docker_ACTION_STOP,
				Containers: []string{"pg"},
			},
		},
	})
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
	handler, _ := setupDockerHookTest(t, state)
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
	stopState := &LegacyDockerFlowState{}
	ctxStop := logging.ContextWithWriter(context.Background(), &stopLogs)
	if err := handler.Execute(ctxStop, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              tasks.HookVars{Plan: plan},
		LegacyDockerState: stopState,
	}, &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
	}); err != nil {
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

	if err := handler.Execute(context.Background(), EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_EXIT,
		Vars:              tasks.HookVars{Plan: plan},
		LegacyDockerState: stopState,
	}, &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_START, OnlyRestoreAffected: true}},
	}); err != nil {
		t.Fatalf("START error = %v", err)
	}
	if !state.containers["pg"].running {
		t.Fatal("pg should be restarted")
	}

	var pauseLogs bytes.Buffer
	pauseState := &LegacyDockerFlowState{}
	ctxPause := logging.ContextWithWriter(context.Background(), &pauseLogs)
	if err := handler.Execute(ctxPause, EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_ENTER,
		Vars:              tasks.HookVars{Plan: plan},
		LegacyDockerState: pauseState,
	}, &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_PAUSE}},
	}); err != nil {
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

	if err := handler.Execute(context.Background(), EdgeEvent{
		Scope:             v1.Hook_SCOPE_TASK_BACKUP,
		Edge:              v1.Hook_EDGE_EXIT,
		Vars:              tasks.HookVars{Plan: plan},
		LegacyDockerState: pauseState,
	}, &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
		Action:     &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_UNPAUSE, OnlyRestoreAffected: true}},
	}); err != nil {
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

func TestDockerLifecycleHandlerModes(t *testing.T) {
	t.Run("stop and restart only affected vs all", func(t *testing.T) {
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"pg":     {id: "id-pg", name: "pg", running: true},
				"redis":  {id: "id-redis", name: "redis", running: true},
				"worker": {id: "id-worker", name: "worker", running: false},
			},
		}
		_, lh := setupDockerHookTest(t, state)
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
		st, err := lh.Enter(context.Background(), ev, hookAffected)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if state.containers["pg"].running || state.containers["redis"].running {
			t.Fatal("expected pg and redis stopped")
		}
		if err := lh.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_EXIT, Vars: tasks.HookVars{Plan: plan}}, hookAffected, st); err != nil {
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
		stAll, err := lh.Enter(context.Background(), ev, hookAll)
		if err != nil {
			t.Fatalf("Enter(all): %v", err)
		}
		if err := lh.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edge: v1.Hook_EDGE_EXIT, Vars: tasks.HookVars{Plan: plan}}, hookAll, stAll); err != nil {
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
		_, lh := setupDockerHookTest(t, state)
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
		st, err := lh.Enter(context.Background(), ev, hook)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if !state.containers["db"].paused || state.containers["off"].paused {
			t.Fatalf("unexpected pause state: db=%+v off=%+v", state.containers["db"], state.containers["off"])
		}
		if err := lh.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hook, st); err != nil {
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
		if err := lh.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hookAll, dockerLifecycleState{}); err != nil {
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
		_, lh := setupDockerHookTest(t, state)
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
		st, err := lh.Enter(context.Background(), ev, hook)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if !state.containers["sidecar"].running {
			t.Fatal("expected sidecar started")
		}
		if err := lh.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hook, st); err != nil {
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
		if err := lh.Exit(logging.ContextWithWriter(context.Background(), &logs), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT, Vars: ev.Vars}, hookAll, dockerLifecycleState{}); err != nil {
			t.Fatalf("Exit(self): %v", err)
		}
		if !state.containers["backrest"].running {
			t.Fatal("backrest self container must remain running on MODE_START_AND_STOP exit")
		}
		if !strings.Contains(logs.String(), "refusing to stop Backrest's own container") {
			t.Fatalf("expected self-stop warning log, got %q", logs.String())
		}
	})

	t.Run("mid-batch enter failure rolls back even when context is cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"first":  {id: "id-1", name: "first", running: true},
				"second": {id: "id-2", name: "second", running: true},
			},
			failStopFor: "second",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/id-2/stop") {
				cancel()
			}
			state.handler()(w, r)
		}))
		t.Cleanup(srv.Close)
		lh := NewDockerLifecycleHandler(docker.NewClientWithHTTP(srv.Client(), srv.URL)).(*dockerLifecycleHandler)

		hook := &v1.Hook{
			Action: &v1.Hook_ActionDockerLifecycle{
				ActionDockerLifecycle: &v1.Hook_DockerLifecycle{
					Mode:       v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART,
					Containers: []string{"first", "second"},
				},
			},
		}
		_, err := lh.Enter(ctx, EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER, Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, hook)
		if err == nil {
			t.Fatal("expected Enter error")
		}
		if !state.containers["first"].running {
			t.Fatal("expected rollback to restart 'first' despite cancelled ctx")
		}
	})

	t.Run("self-container guard on stop and pause enter", func(t *testing.T) {
		state := &fakeHookDockerServer{
			containers: map[string]*hookTestContainer{
				"backrest": {id: "id-backrest", name: "backrest", running: true},
				"pg":       {id: "id-pg", name: "pg", running: true},
			},
		}
		_, lh := setupDockerHookTest(t, state)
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
		st, err := lh.Enter(logging.ContextWithWriter(context.Background(), &stopLogs), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, stopHook)
		if err != nil {
			t.Fatalf("STOP Enter: %v", err)
		}
		if !state.containers["backrest"].running || state.containers["pg"].running {
			t.Fatal("expected backrest running and pg stopped")
		}
		if !strings.Contains(stopLogs.String(), "refusing to stop Backrest's own container") {
			t.Fatalf("expected self-stop warning log, got %q", stopLogs.String())
		}
		if err := lh.Exit(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, stopHook, st); err != nil {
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
		pst, err := lh.Enter(logging.ContextWithWriter(context.Background(), &pauseLogs), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, pauseHook)
		if err != nil {
			t.Fatalf("PAUSE Enter: %v", err)
		}
		if state.containers["backrest"].paused || !state.containers["pg"].paused {
			t.Fatal("expected backrest unpaused and pg paused")
		}
		if !strings.Contains(pauseLogs.String(), "refusing to pause Backrest's own container") {
			t.Fatalf("expected self-pause warning log, got %q", pauseLogs.String())
		}
		if err := lh.Exit(context.Background(), EdgeEvent{Vars: tasks.HookVars{Plan: &v1.Plan{Id: "p1"}}}, pauseHook, pst); err != nil {
			t.Fatalf("PAUSE Exit: %v", err)
		}
	})
}

func TestLegacyDockerOnlyRestoreAffectedWithNilStateIsNoop(t *testing.T) {
	state := &fakeHookDockerServer{
		containers: map[string]*hookTestContainer{
			"pg": {id: "id-pg", name: "pg", running: false},
			"db": {id: "id-db", name: "db", running: true, paused: true},
		},
	}
	handler, _ := setupDockerHookTest(t, state)

	startHook := &v1.Hook{
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:              v1.Hook_Docker_ACTION_START,
				Containers:          []string{"pg"},
				OnlyRestoreAffected: true,
			},
		},
	}
	if err := handler.Execute(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, startHook); err != nil {
		t.Fatalf("START with nil LegacyDockerState: %v", err)
	}
	if state.containers["pg"].running {
		t.Fatal("pg must not be started when OnlyRestoreAffected=true and LegacyDockerState is nil")
	}

	unpauseHook := &v1.Hook{
		Action: &v1.Hook_ActionDocker{
			ActionDocker: &v1.Hook_Docker{
				Action:              v1.Hook_Docker_ACTION_UNPAUSE,
				Containers:          []string{"db"},
				OnlyRestoreAffected: true,
			},
		},
	}
	if err := handler.Execute(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, unpauseHook); err != nil {
		t.Fatalf("UNPAUSE with nil LegacyDockerState: %v", err)
	}
	if !state.containers["db"].paused {
		t.Fatal("db must not be unpaused when OnlyRestoreAffected=true and LegacyDockerState is nil")
	}
}
