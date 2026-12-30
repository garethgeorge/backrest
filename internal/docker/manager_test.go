package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
)

type fakeDockerState struct {
	mu            sync.Mutex
	available     bool
	containers    map[string]ContainerInspect
	failInspectID string
	eventsCh      chan string
	listCalls     atomic.Int32
}

func newFakeDockerServer(state *fakeDockerState) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		avail := state.available
		state.mu.Unlock()
		if !avail {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"daemon down"}`))
			return
		}

		switch reqPath := stripAPIVersion(r.URL.Path); reqPath {
		case "/version":
			_, _ = w.Write([]byte(`{"Version":"29.0.0"}`))
		case "/events":
			state.mu.Lock()
			ch := state.eventsCh
			state.mu.Unlock()
			if ch == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case line, ok := <-ch:
					if !ok {
						return
					}
					_, _ = fmt.Fprintln(w, line)
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
				}
			}
		case "/containers/json":
			state.listCalls.Add(1)
			state.mu.Lock()
			var list []ContainerSummary
			for _, c := range state.containers {
				list = append(list, ContainerSummary{
					ID:     c.ID,
					Names:  []string{c.Name},
					Image:  c.Config.Image,
					State:  c.State.Status,
					Status: "Up",
					Labels: c.Config.Labels,
					Mounts: c.Mounts,
				})
			}
			state.mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
		default:
			if len(reqPath) > len("/containers/") {
				rest := reqPath[len("/containers/"):]
				if idx := bytes.Index([]byte(rest), []byte("/json")); idx != -1 {
					idOrName := rest[:idx]
					state.mu.Lock()
					if state.failInspectID != "" && idOrName == state.failInspectID {
						state.mu.Unlock()
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte(`{"message":"corrupt container metadata"}`))
						return
					}
					var found *ContainerInspect
					for _, c := range state.containers {
						if c.ID == idOrName || NormalizeContainerName(c.Name) == NormalizeContainerName(idOrName) {
							cc := c
							found = &cc
							break
						}
					}
					state.mu.Unlock()
					if found == nil {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message":"container not found"}`))
						return
					}
					_ = json.NewEncoder(w).Encode(found)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestManagerPollAndSyncDiffIdempotency(t *testing.T) {
	directDir1 := filepath.Join(t.TempDir(), "app-data")
	directDir2 := filepath.Join(t.TempDir(), "app-extra")
	if err := os.MkdirAll(directDir1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directDir2, 0755); err != nil {
		t.Fatal(err)
	}

	state := &fakeDockerState{
		available: true,
		containers: map[string]ContainerInspect{
			"app": {
				ID:   "cid-app",
				Name: "/my-app",
				State: ContainerState{
					Status:  "running",
					Running: true,
				},
				Config: ContainerConfig{
					Image:  "postgres:16",
					Labels: map[string]string{"com.docker.compose.project": "web", "com.docker.compose.service": "db"},
				},
				Mounts: []MountPoint{
					{Type: "bind", Source: directDir1, Destination: "/data", RW: true},
				},
			},
		},
	}
	srv := newFakeDockerServer(state)
	defer srv.Close()

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Modno:    1,
				Instance: "test-inst",
				Repos:    []*v1.Repo{{Id: "r1", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
				Plans: []*v1.Plan{
					{
						Id:   "docker-my-app",
						Repo: "r1",
						Docker: &v1.DockerPlanConfig{
							Containers: []*v1.DockerContainerTarget{
								{
									ContainerName:  "my-app",
									AutoSyncMounts: true,
								},
							},
						},
					},
					{
						Id:   "docker-other",
						Repo: "r1",
						Docker: &v1.DockerPlanConfig{
							Containers: []*v1.DockerContainerTarget{
								{
									ContainerName:  "my-app",
									AutoSyncMounts: true,
								},
							},
						},
					},
					{
						Id:    "docker-missing",
						Repo:  "r1",
						Paths: []string{"/existing/path"},
						Docker: &v1.DockerPlanConfig{
							Containers: []*v1.DockerContainerTarget{
								{
									ContainerName:  "missing-container",
									AutoSyncMounts: true,
								},
							},
						},
					},
				},
			},
		},
	}
	onChangeCh := cfgMgr.OnConfigChanged().SubscribeWithCapacity(8)
	defer cfgMgr.OnConfigChanged().Unsubscribe(onChangeCh)
	configChanges := 0
	drainConfigChanges := func() int {
		for {
			select {
			case <-onChangeCh:
				configChanges++
			default:
				return configChanges
			}
		}
	}

	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), cfgMgr)
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return false, nil }

	// First sync populates CachedDirectPaths and Compose metadata for my-app, leaving plan.Paths and missing-container intact.
	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("PollAndSync #1 error = %v", err)
	}
	cfg1, err := cfgMgr.Get()
	if err != nil {
		t.Fatalf("cfgMgr.Get() #1 error = %v", err)
	}
	if cfg1.Modno != 2 {
		t.Fatalf("expected Modno 2 after initial diff, got %d", cfg1.Modno)
	}
	if got := drainConfigChanges(); got != 1 {
		t.Fatalf("expected 1 config change notification, got %d", got)
	}
	appPlan := config.FindPlan(cfg1, "docker-my-app")
	if len(appPlan.Paths) != 0 {
		t.Fatalf("expected Docker sync not to populate plan.Paths, got %v", appPlan.Paths)
	}
	target0 := appPlan.Docker.Containers[0]
	if target0.ComposeProject != "web" || target0.ComposeService != "db" {
		t.Fatalf("unexpected synced compose metadata: %+v", target0)
	}
	if !slices.Equal(target0.CachedDirectPaths, []string{directDir1}) {
		t.Fatalf("expected CachedDirectPaths [%s], got %v", directDir1, target0.CachedDirectPaths)
	}
	missingPlan := config.FindPlan(cfg1, "docker-missing")
	if len(missingPlan.Paths) != 1 || missingPlan.Paths[0] != "/existing/path" {
		t.Fatalf("missing container plan paths should be preserved, got %v", missingPlan.Paths)
	}

	// Second sync with no changes must NOT increment Modno or emit config change.
	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("PollAndSync #2 error = %v", err)
	}
	cfg2, err := cfgMgr.Get()
	if err != nil {
		t.Fatalf("cfgMgr.Get() #2 error = %v", err)
	}
	if cfg2.Modno != 2 || drainConfigChanges() != 1 {
		t.Fatalf("expected no-op on identical state, got Modno=%d configChanges=%d", cfg2.Modno, configChanges)
	}

	// Add a new mount to the running container -> auto-sync picks up diff.
	state.mu.Lock()
	c := state.containers["app"]
	c.Mounts = append(c.Mounts, MountPoint{Type: "bind", Source: directDir2, Destination: "/extra", RW: true})
	state.containers["app"] = c
	state.mu.Unlock()

	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("PollAndSync #3 error = %v", err)
	}
	cfg3, err := cfgMgr.Get()
	if err != nil {
		t.Fatalf("cfgMgr.Get() #3 error = %v", err)
	}
	if cfg3.Modno != 3 || drainConfigChanges() != 2 {
		t.Fatalf("expected Modno=3 configChanges=2 after new mount, got Modno=%d configChanges=%d", cfg3.Modno, configChanges)
	}
	appPlan = config.FindPlan(cfg3, "docker-my-app")
	if len(appPlan.Paths) != 0 {
		t.Fatalf("expected Docker sync not to populate plan.Paths, got %v", appPlan.Paths)
	}
	if len(appPlan.Docker.Containers[0].CachedDirectPaths) != 2 {
		t.Fatalf("expected 2 synced CachedDirectPaths, got %v", appPlan.Docker.Containers[0].CachedDirectPaths)
	}

	// ListContainers stamps sorted PlanIds and IsDatabase.
	resp := mgr.ListContainers(context.Background(), false)
	if !resp.Available || len(resp.Containers) != 1 {
		t.Fatalf("unexpected ListContainers response: %+v", resp)
	}
	gotPlanIDs := resp.Containers[0].PlanIds
	if len(gotPlanIDs) != 2 || gotPlanIDs[0] != "docker-my-app" || gotPlanIDs[1] != "docker-other" || !resp.Containers[0].IsDatabase {
		t.Fatalf("unexpected DockerContainer metadata: %+v", resp.Containers[0])
	}

	// Daemon unavailable degrades gracefully without mutating config.
	state.mu.Lock()
	state.available = false
	state.mu.Unlock()
	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("expected nil error when daemon unavailable, got %v", err)
	}
	respDown := mgr.ListContainers(context.Background(), false)
	if respDown.Available || len(respDown.Containers) != 0 {
		t.Fatalf("expected unavailable empty snapshot, got %+v", respDown)
	}
}

func TestManagerPrepareBackupDirectAndNeedsMount(t *testing.T) {
	directDir := filepath.Join(t.TempDir(), "bind-dir")
	if err := os.MkdirAll(directDir, 0755); err != nil {
		t.Fatal(err)
	}

	state := &fakeDockerState{
		available: true,
		containers: map[string]ContainerInspect{
			"svc": {
				ID:     "cid-svc",
				Name:   "/svc",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "myapp:1"},
				Mounts: []MountPoint{
					{Type: "bind", Source: directDir, Destination: "/config", RW: true},
					{Type: "volume", Name: "vol-data", Source: "/unreadable/root/vol/_data", Destination: "/var/lib/app", RW: true},
					{Type: "bind", Source: "/etc/localtime", Destination: "/etc/localtime", RW: false},
					{Type: "bind", Source: "/unreadable/ro-cfg", Destination: "/etc/app.conf", RW: false},
				},
			},
			"unreadable-only": {
				ID:     "cid-unreadable",
				Name:   "/unreadable-only",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "myapp:1"},
				Mounts: []MountPoint{
					{Type: "volume", Name: "vol-secret", Source: "/var/lib/docker/volumes/vol-secret/_data", Destination: "/data", RW: true},
				},
			},
		},
	}
	srv := newFakeDockerServer(state)
	defer srv.Close()

	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), nil)
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return true, nil }
	mgr.probeReadable = func(p string) bool { return p == directDir }
	// Override translate host mapping just for directDir via inContainer=false.
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return false, nil }

	plan := &v1.Plan{
		Id:   "docker-svc",
		Repo: "r1",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{
					ContainerName:  "svc",
					AutoSyncMounts: true,
				},
			},
		},
	}

	var logBuf bytes.Buffer
	ctx := logging.ContextWithWriter(context.Background(), &logBuf)
	paths, warnings, err := mgr.ResolveBackupPaths(ctx, plan)
	if err != nil {
		t.Fatalf("ResolveBackupPaths() error = %v", err)
	}
	if !slices.Equal(paths, []string{directDir}) {
		t.Fatalf("expected only direct path [%s], got %v", directDir, paths)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "svc:/var/lib/app") {
		t.Fatalf("expected 1 auto-sync warning for svc:/var/lib/app (and none for ro bind or system path), got %v", warnings)
	}

	// Explicit selection of a read-only unreadable mount does warn when AutoSyncMounts is false.
	explicitPlan := &v1.Plan{
		Id:   "docker-svc-explicit",
		Repo: "r1",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{
					ContainerName:     "svc",
					AutoSyncMounts:    false,
					MountDestinations: []string{"/config", "/etc/app.conf"},
				},
			},
		},
	}
	_, explicitWarnings, err := mgr.ResolveBackupPaths(ctx, explicitPlan)
	if err != nil {
		t.Fatalf("ResolveBackupPaths() explicit error = %v", err)
	}
	if len(explicitWarnings) != 1 || !strings.Contains(explicitWarnings[0], "svc:/etc/app.conf") {
		t.Fatalf("expected 1 explicit warning for svc:/etc/app.conf, got %v", explicitWarnings)
	}

	// Unreadable-only container fails with clear error rather than copying volumes to staging.
	unreadablePlan := &v1.Plan{
		Id:   "docker-unreadable",
		Repo: "r1",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{ContainerName: "unreadable-only", AutoSyncMounts: true},
			},
		},
	}
	if _, _, err := mgr.ResolveBackupPaths(ctx, unreadablePlan); err == nil {
		t.Fatal("expected error for plan with no directly readable mounts")
	}

	// Missing container falls back to cached direct paths when present.
	missingDirectPlan := &v1.Plan{
		Id:   "docker-gone-direct",
		Repo: "r1",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{
					ContainerName:     "gone",
					AutoSyncMounts:    true,
					CachedDirectPaths: []string{directDir},
				},
			},
		},
	}
	fallbackPaths, _, err := mgr.ResolveBackupPaths(ctx, missingDirectPlan)
	if err != nil {
		t.Fatalf("ResolveBackupPaths() fallback error = %v", err)
	}
	if !slices.Equal(fallbackPaths, []string{directDir}) {
		t.Fatalf("unexpected fallback paths: %v", fallbackPaths)
	}
}

func TestManagerMultiContainerStalePathsAndPartialFallback(t *testing.T) {
	directDirA := filepath.Join(t.TempDir(), "dir-a")
	directDirA2 := filepath.Join(t.TempDir(), "dir-a2")
	directDirB := filepath.Join(t.TempDir(), "dir-b")
	for _, d := range []string{directDirA, directDirA2, directDirB} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	state := &fakeDockerState{
		available: true,
		containers: map[string]ContainerInspect{
			"alpha": {
				ID:     "cid-alpha",
				Name:   "/alpha",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "postgres:16"},
				Mounts: []MountPoint{
					{Type: "bind", Source: directDirA, Destination: "/config", RW: true},
					{Type: "bind", Source: directDirA2, Destination: "/extra", RW: true},
				},
			},
			"beta": {
				ID:     "cid-beta",
				Name:   "/beta",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "redis:7"},
				Mounts: []MountPoint{
					{Type: "bind", Source: directDirB, Destination: "/config", RW: true},
				},
			},
		},
	}
	srv := newFakeDockerServer(state)
	defer srv.Close()

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Modno:    1,
				Instance: "test-inst",
				Repos:    []*v1.Repo{{Id: "r1", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
				Plans: []*v1.Plan{
					{
						Id:   "docker-hourly",
						Repo: "r1",
						Docker: &v1.DockerPlanConfig{
							Containers: []*v1.DockerContainerTarget{
								{ContainerName: "alpha", AutoSyncMounts: true},
								{ContainerName: "beta", AutoSyncMounts: true},
							},
						},
					},
				},
			},
		},
	}
	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), cfgMgr)
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return false, nil }

	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("PollAndSync #1 error = %v", err)
	}
	cfg1, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	hourly := config.FindPlan(cfg1, "docker-hourly")
	if len(hourly.Paths) != 0 {
		t.Fatalf("expected plan.Paths untouched by Docker sync, got %v", hourly.Paths)
	}
	wantAlpha1 := []string{directDirA, directDirA2}
	slices.Sort(wantAlpha1)
	if !slices.Equal(hourly.Docker.Containers[0].CachedDirectPaths, wantAlpha1) {
		t.Fatalf("got alpha CachedDirectPaths %v, want %v", hourly.Docker.Containers[0].CachedDirectPaths, wantAlpha1)
	}
	if !slices.Equal(hourly.Docker.Containers[1].CachedDirectPaths, []string{directDirB}) {
		t.Fatalf("got beta CachedDirectPaths %v, want [%s]", hourly.Docker.Containers[1].CachedDirectPaths, directDirB)
	}

	// Remove beta from Docker (simulating offline/recreating sibling), AND exclude /extra on alpha.
	state.mu.Lock()
	delete(state.containers, "beta")
	state.mu.Unlock()

	if err := cfgMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		p := config.FindPlan(cfg, "docker-hourly")
		p.Docker.Containers[0].ExcludedMountDestinations = []string{"/extra"}
		return cfg, nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("PollAndSync partial error = %v", err)
	}
	cfg2, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	hourly2 := config.FindPlan(cfg2, "docker-hourly")
	// Excluded directDirA2 must be dropped immediately from alpha's cache while offline beta's directDirB is preserved.
	if !slices.Equal(hourly2.Docker.Containers[0].CachedDirectPaths, []string{directDirA}) {
		t.Fatalf("expected alpha CachedDirectPaths [%s], got %v", directDirA, hourly2.Docker.Containers[0].CachedDirectPaths)
	}
	if !slices.Equal(hourly2.Docker.Containers[1].CachedDirectPaths, []string{directDirB}) {
		t.Fatalf("expected offline beta CachedDirectPaths [%s], got %v", directDirB, hourly2.Docker.Containers[1].CachedDirectPaths)
	}
	wantAfterExclude := []string{directDirA, directDirB}
	slices.Sort(wantAfterExclude)

	// ResolveBackupPaths when alpha is live and beta is 404 keeps BOTH alpha's live mount and beta's CachedDirectPaths.
	partialPaths, _, err := mgr.ResolveBackupPaths(context.Background(), hourly2)
	if err != nil {
		t.Fatalf("ResolveBackupPaths partial error = %v", err)
	}
	gotPrepared := slices.Clone(partialPaths)
	slices.Sort(gotPrepared)
	if !slices.Equal(gotPrepared, wantAfterExclude) {
		t.Fatalf("expected prepared paths %v, got %v", wantAfterExclude, gotPrepared)
	}

	// Removing alpha leaves only beta's cached path in ResolveBackupPaths.
	if err := cfgMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		p := config.FindPlan(cfg, "docker-hourly")
		p.Docker.Containers = []*v1.DockerContainerTarget{p.Docker.Containers[1]} // beta only
		return cfg, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatalf("PollAndSync after container removal error = %v", err)
	}
	cfg3, err := cfgMgr.Get()
	if err != nil {
		t.Fatal(err)
	}
	hourly3 := config.FindPlan(cfg3, "docker-hourly")
	if !slices.Equal(hourly3.Docker.Containers[0].CachedDirectPaths, []string{directDirB}) {
		t.Fatalf("expected only beta's cached path [%s] after removing alpha, got %v", directDirB, hourly3.Docker.Containers[0].CachedDirectPaths)
	}
	afterRemovalPaths, _, err := mgr.ResolveBackupPaths(context.Background(), hourly3)
	if err != nil {
		t.Fatalf("ResolveBackupPaths after removal error = %v", err)
	}
	if !slices.Equal(afterRemovalPaths, []string{directDirB}) {
		t.Fatalf("expected ResolveBackupPaths [%s] after removing alpha, got %v", directDirB, afterRemovalPaths)
	}
}

func TestManagerRunEventDebounceAndOnChange(t *testing.T) {
	directDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(directDir, 0755); err != nil {
		t.Fatal(err)
	}

	eventsCh := make(chan string, 10)
	state := &fakeDockerState{
		available: true,
		eventsCh:  eventsCh,
		containers: map[string]ContainerInspect{
			"app": {
				ID:     "cid-app",
				Name:   "/app",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "nginx:1"},
				Mounts: []MountPoint{
					{Type: "bind", Source: directDir, Destination: "/usr/share/nginx/html", RW: true},
				},
			},
		},
	}
	srv := newFakeDockerServer(state)
	defer srv.Close()

	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: &v1.Config{
				Version:  migrations.CurrentVersion,
				Modno:    1,
				Instance: "test-inst",
				Repos:    []*v1.Repo{{Id: "r1", Uri: "file:///tmp/repo", Guid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
			},
		},
	}

	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), cfgMgr)
	mgr.eventDebounce = 60 * time.Millisecond
	mgr.eventBackoffMin = 20 * time.Millisecond
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return false, nil }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.Run(ctx)
	}()

	// Startup triggers exactly 1 initial poll.
	deadline := time.Now().Add(2 * time.Second)
	for state.listCalls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := state.listCalls.Load(); got != 1 {
		t.Fatalf("expected 1 startup poll, got %d", got)
	}

	// Idle window: no extra polls without events or config changes.
	time.Sleep(120 * time.Millisecond)
	if got := state.listCalls.Load(); got != 1 {
		t.Fatalf("expected no idle polls, got %d", got)
	}

	// Burst of 5 Docker container events coalesces into 1 debounced poll.
	for range 5 {
		eventsCh <- `{"Type":"container","Action":"start"}`
	}
	deadline = time.Now().Add(2 * time.Second)
	for state.listCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := state.listCalls.Load(); got != 2 {
		t.Fatalf("expected burst to coalesce into 1 debounced poll (total 2), got %d", got)
	}

	// External config change adding a Docker plan triggers an immediate sync.
	if err := cfgMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Plans = []*v1.Plan{
			{
				Id:   "docker-app",
				Repo: "r1",
				Docker: &v1.DockerPlanConfig{
					Containers: []*v1.DockerContainerTarget{
						{ContainerName: "app", AutoSyncMounts: true},
					},
				},
			},
		}
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cfg, _ := cfgMgr.Get()
		if p := config.FindPlan(cfg, "docker-app"); p != nil && len(p.Docker.GetContainers()) == 1 && slices.Equal(p.Docker.Containers[0].CachedDirectPaths, []string{directDir}) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cfgFinal, _ := cfgMgr.Get()
	p := config.FindPlan(cfgFinal, "docker-app")
	if p == nil || len(p.Docker.GetContainers()) != 1 || !slices.Equal(p.Docker.Containers[0].CachedDirectPaths, []string{directDir}) {
		t.Fatalf("expected OnChange sync to populate target CachedDirectPaths, got %+v", p)
	}
	if len(p.Paths) != 0 {
		t.Fatalf("expected plan.Paths untouched by Docker sync, got %v", p.Paths)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Manager.Run did not exit cleanly after ctx cancel")
	}
}

func TestManagerSingleContainerInspectErrorDoesNotBreakDiscovery(t *testing.T) {
	state := &fakeDockerState{
		available:     true,
		failInspectID: "cid-bad",
		containers: map[string]ContainerInspect{
			"good": {
				ID:     "cid-good",
				Name:   "/good",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "nginx:1"},
			},
			"bad": {
				ID:     "cid-bad",
				Name:   "/bad",
				State:  ContainerState{Status: "running", Running: true},
				Config: ContainerConfig{Image: "nginx:1"},
			},
		},
	}
	srv := newFakeDockerServer(state)
	defer srv.Close()

	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), nil)
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return false, nil }

	resp := mgr.ListContainers(context.Background(), true)
	if !resp.Available {
		t.Fatalf("expected daemon to remain available despite single container inspect error, got error %q", resp.Error)
	}
	if len(resp.Containers) != 1 || resp.Containers[0].Name != "good" {
		t.Fatalf("expected [good] container, got %+v", resp.Containers)
	}
}

func TestManagerPrepareBackupErrorsHandled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), nil)
	_, _, err := mgr.ResolveBackupPaths(context.Background(), &v1.Plan{
		Id:     "p",
		Repo:   "r",
		Docker: &v1.DockerPlanConfig{Containers: []*v1.DockerContainerTarget{{ContainerName: "c", AutoSyncMounts: true}}},
	})
	if err == nil || errors.Is(err, ErrContainerNotFound) {
		t.Fatalf("expected 500 inspect error, got %v", err)
	}
}

func TestManagerResolveBackupPathsDetectsSelfAfterInitialUnavailable(t *testing.T) {
	dir, state := t.TempDir(), &fakeDockerState{containers: map[string]ContainerInspect{
		"app": {ID: "cid-app", Name: "/app", State: ContainerState{Status: "running", Running: true}, Config: ContainerConfig{Image: "nginx:1"},
			Mounts: []MountPoint{{Type: "bind", Source: "/host/app-data", Destination: "/data", RW: true}}},
	}}
	srv := newFakeDockerServer(state)
	defer srv.Close()
	mgr, calls := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), nil), atomic.Int32{}
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) {
		calls.Add(1)
		return true, []PathMapping{{HostSource: "/host/app-data", ContainerDest: dir}}
	}
	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	state.available = true
	plan := &v1.Plan{Id: "docker-app", Repo: "r1", Docker: &v1.DockerPlanConfig{Containers: []*v1.DockerContainerTarget{{ContainerName: "app", AutoSyncMounts: true}}}}
	if paths, _, err := mgr.ResolveBackupPaths(context.Background(), plan); err != nil || calls.Load() == 0 || !slices.Equal(paths, []string{dir}) {
		t.Fatalf("got (%v,%v) calls=%d, want [%s]", paths, err, calls.Load(), dir)
	}
}

func TestManagerDiscoverFailsWhenAllInspectsFailOrCancelled(t *testing.T) {
	state := &fakeDockerState{available: true, failInspectID: "cid-only", containers: map[string]ContainerInspect{
		"only": {ID: "cid-only", Name: "/only", State: ContainerState{Status: "running", Running: true}, Config: ContainerConfig{Image: "nginx:1"}},
	}}
	srv := newFakeDockerServer(state)
	defer srv.Close()
	mgr := NewManager(NewClientWithHTTP(srv.Client(), srv.URL), nil)
	mgr.selfDetect = func([]ContainerInspect) (bool, []PathMapping) { return false, nil }
	if err := mgr.PollAndSync(context.Background()); err == nil || mgr.ListContainers(context.Background(), false).Available {
		t.Fatal("expected PollAndSync error and Available=false when every inspect fails")
	}
	state.failInspectID = ""
	if err := mgr.PollAndSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := mgr.PollAndSync(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if after := mgr.ListContainers(context.Background(), false); !after.Available || len(after.Containers) != 1 {
		t.Fatalf("cancelled PollAndSync must preserve cached discovery, got %+v", after)
	}
}

type failingUpdateStore struct {
	config.MemoryStore
	updateErr error
}

func (s *failingUpdateStore) Update(cfg *v1.Config) error {
	if s.updateErr != nil {
		return s.updateErr
	}
	return s.MemoryStore.Update(cfg)
}

func TestManagerSyncConfiguredPlansRestoresDigestOnTransformError(t *testing.T) {
	store := &failingUpdateStore{MemoryStore: config.MemoryStore{Config: &v1.Config{
		Version: migrations.CurrentVersion, Modno: 1, Instance: "i",
		Repos: []*v1.Repo{{Id: "r1", Uri: "file:///tmp/repo", Guid: strings.Repeat("a", 64)}},
		Plans: []*v1.Plan{{Id: "docker-app", Repo: "r1", Docker: &v1.DockerPlanConfig{Containers: []*v1.DockerContainerTarget{{ContainerName: "app", AutoSyncMounts: true}}}}},
	}}}
	cfgMgr := &config.ConfigManager{Store: store}
	_, _ = cfgMgr.Get()
	store.updateErr = errors.New("write rejected")
	mgr := NewManager(nil, cfgMgr)
	if err := mgr.syncConfiguredPlans([]*v1.DockerContainer{{Name: "app", ComposeProject: "proj", ComposeService: "svc"}}); err == nil {
		t.Fatal("expected syncConfiguredPlans error")
	}
	store.updateErr = nil
	_ = cfgMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.Plans[0].Docker.Containers[0].ComposeProject, cfg.Plans[0].Docker.Containers[0].ComposeService = "proj", "svc"
		cfg.Modno++
		return cfg, nil
	})
	if mgr.shouldSkipConfigEvent() {
		t.Fatal("expected shouldSkipConfigEvent()=false after failed Transform")
	}
}
