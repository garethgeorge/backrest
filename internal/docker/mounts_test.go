package docker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestTranslateHostPath(t *testing.T) {
	mappings := []PathMapping{
		{HostSource: "/srv/data/sub", ContainerDest: "/sub-mount"},
		{HostSource: "/srv/data", ContainerDest: "/userdata"},
		{HostSource: "/var/lib/docker/volumes", ContainerDest: "/docker-volumes"},
		{HostSource: `C:\srv\data`, ContainerDest: "/userdata"},
	}

	tests := []struct {
		name        string
		hostPath    string
		inContainer bool
		wantPath    string
		wantOK      bool
	}{
		{
			name:        "on host returns cleaned path directly",
			hostPath:    "/var/lib/docker/volumes/pgdata/_data/",
			inContainer: false,
			wantPath:    "/var/lib/docker/volumes/pgdata/_data",
			wantOK:      true,
		},
		{
			name:        "in container matches longest prefix",
			hostPath:    "/srv/data/sub/db",
			inContainer: true,
			wantPath:    "/sub-mount/db",
			wantOK:      true,
		},
		{
			name:        "in container matches exact mount",
			hostPath:    "/srv/data",
			inContainer: true,
			wantPath:    "/userdata",
			wantOK:      true,
		},
		{
			name:        "in container does not match partial sibling directory name",
			hostPath:    "/srv/database/files",
			inContainer: true,
			wantPath:    "",
			wantOK:      false,
		},
		{
			name:        "in container unmapped host path returns false",
			hostPath:    "/opt/app/config",
			inContainer: true,
			wantPath:    "",
			wantOK:      false,
		},
		{
			name:        "windows host path returns cleaned path directly",
			hostPath:    `C:\srv\data\`,
			inContainer: false,
			wantPath:    `C:\srv\data`,
			wantOK:      true,
		},
		{
			name:        "windows host bind maps cleanly to posix container path",
			hostPath:    `C:\srv\data\sub`,
			inContainer: true,
			wantPath:    "/userdata/sub",
			wantOK:      true,
		},
		{name: "windows host bind matches case-insensitively and preserves suffix casing", hostPath: `c:\SRV\DATA\SubDir\File.txt`, inContainer: true, wantPath: "/userdata/SubDir/File.txt", wantOK: true},
		{name: "windows exact host bind matches case-insensitively", hostPath: `c:\SRV\Data`, inContainer: true, wantPath: "/userdata", wantOK: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := TranslateHostPath(tc.hostPath, tc.inContainer, mappings)
			if ok != tc.wantOK || got != tc.wantPath {
				t.Errorf("TranslateHostPath(%q, %v) = (%q, %v), want (%q, %v)",
					tc.hostPath, tc.inContainer, got, ok, tc.wantPath, tc.wantOK)
			}
		})
	}
}

func TestDetectSelfContainerWith(t *testing.T) {
	containers := []ContainerInspect{
		{
			ID:     "1111111111112222222222223333333333334444444444445555555555556666",
			Name:   "/host-net-app",
			Config: ContainerConfig{Hostname: "devbox"},
			Mounts: []MountPoint{{Type: "bind", Source: "/host-only", Destination: "/app"}},
		},
		{
			ID:     "aaaa1111bbbb2222cccc3333dddd4444eeee5555ffff66667777888899990000",
			Name:   "/backrest",
			Config: ContainerConfig{Hostname: "backrest"},
			Mounts: []MountPoint{
				{Type: "bind", Source: "/srv", Destination: "/userdata"},
				{Type: "bind", Source: "/srv/immich", Destination: "/immich"},
				{Type: "tmpfs", Source: "", Destination: "/tmp"},
			},
		},
	}

	// Host install with hostname matching a network_mode:host container must NOT match.
	inCont, mappings := detectSelfContainerWith(false, "", "devbox", containers)
	if inCont || len(mappings) != 0 {
		t.Fatalf("expected host install not to match container, got inCont=%v mappings=%v", inCont, mappings)
	}

	// Containerized match via cgroup ID sorts longest HostSource first.
	inCont, mappings = detectSelfContainerWith(true, "aaaa1111bbbb2222cccc3333dddd4444eeee5555ffff66667777888899990000", "other", containers)
	if !inCont || len(mappings) != 2 {
		t.Fatalf("expected 2 mappings, got inCont=%v mappings=%+v", inCont, mappings)
	}
	if mappings[0].HostSource != "/srv/immich" || mappings[1].HostSource != "/srv" {
		t.Errorf("unexpected mapping sort order: %+v", mappings)
	}

	// Containerized fallback matches strictly against ShortID(ID), NOT Config.Hostname collisions.
	inCont, mappings = detectSelfContainerWith(true, "", "backrest", containers)
	if !inCont || len(mappings) != 0 {
		t.Fatalf("expected arbitrary Config.Hostname collision to not match, got inCont=%v mappings=%+v", inCont, mappings)
	}
	inCont, mappings = detectSelfContainerWith(true, "", "aaaa1111bbbb", containers)
	if !inCont || len(mappings) != 2 {
		t.Fatalf("expected ShortID hostname match inside container, got inCont=%v mappings=%+v", inCont, mappings)
	}
}

func TestIsSelfContainerWith(t *testing.T) {
	backrest := ContainerInspect{
		ID:     "aaaa1111bbbb2222cccc3333dddd4444eeee5555ffff66667777888899990000",
		Name:   "/backrest",
		Config: ContainerConfig{Hostname: "backrest"},
	}
	other := ContainerInspect{
		ID:     "1111111111112222222222223333333333334444444444445555555555556666",
		Name:   "/other",
		Config: ContainerConfig{Hostname: "backrest"},
	}

	if isSelfContainerWith(false, "", "aaaa1111bbbb", backrest) {
		t.Fatal("host install must return false when not in container env and selfID is empty")
	}
	if !isSelfContainerWith(true, backrest.ID, "other-host", backrest) {
		t.Fatal("full cgroup selfID should match")
	}
	if !isSelfContainerWith(true, "aaaa1111bbbb", "other-host", backrest) {
		t.Fatal("prefix selfID should match")
	}
	if isSelfContainerWith(true, backrest.ID, "backrest", other) {
		t.Fatal("non-matching selfID must return false")
	}
	if !isSelfContainerWith(true, "", "aaaa1111bbbb", backrest) {
		t.Fatal("ShortID hostname match inside container should return true")
	}
	if isSelfContainerWith(true, "", "backrest", other) {
		t.Fatal("arbitrary Config.Hostname collision must return false")
	}
}

func TestClassifyMount(t *testing.T) {
	alwaysReadable := func(string) bool { return true }
	neverReadable := func(string) bool { return false }

	mappings := []PathMapping{
		{HostSource: "/srv/app", ContainerDest: "/userdata/app"},
	}

	t.Run("tmpfs is unavailable and not recommended", func(t *testing.T) {
		got := ClassifyMount(MountPoint{Type: "tmpfs", Destination: "/run"}, false, nil, alwaysReadable)
		if got.AccessMode != v1.DockerMount_ACCESS_UNAVAILABLE || got.Recommended || got.SkipReason != "tmpfs" {
			t.Fatalf("unexpected mount classification: %+v", got)
		}
	})

	t.Run("docker socket is unavailable and not recommended", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "bind",
			Source:      "/var/run/docker.sock",
			Destination: "/var/run/docker.sock",
			RW:          false,
		}, false, nil, alwaysReadable)
		if got.AccessMode != v1.DockerMount_ACCESS_UNAVAILABLE || got.Recommended || got.SkipReason != "socket" {
			t.Fatalf("expected unavailable socket mount, got %+v", got)
		}
	})

	t.Run("virtual proc mount is unavailable", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "bind",
			Source:      "/proc/cpuinfo",
			Destination: "/proc/cpuinfo",
			RW:          false,
		}, false, nil, alwaysReadable)
		if got.AccessMode != v1.DockerMount_ACCESS_UNAVAILABLE || got.Recommended || got.SkipReason != "system path" {
			t.Fatalf("expected unavailable /proc mount, got %+v", got)
		}
	})

	t.Run("system path file is not recommended", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "bind",
			Source:      "/etc/localtime",
			Destination: "/etc/localtime",
			RW:          false,
		}, false, nil, alwaysReadable)
		if got.Recommended || got.SkipReason != "system path" || got.AccessMode != v1.DockerMount_ACCESS_DIRECT {
			t.Fatalf("expected system path skip reason, got %+v", got)
		}
	})

	t.Run("read-only bind is not recommended", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "bind",
			Source:      "/srv/app/config.yml",
			Destination: "/app/config.yml",
			RW:          false,
		}, true, mappings, alwaysReadable)
		if got.Recommended || got.SkipReason != "read-only" || got.AccessMode != v1.DockerMount_ACCESS_DIRECT {
			t.Fatalf("unexpected ro bind classification: %+v", got)
		}
	})

	t.Run("unreadable volume inside container reports ACCESS_NEEDS_MOUNT and hint", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "volume",
			Name:        "pgdata",
			Source:      "/var/lib/docker/volumes/pgdata/_data",
			Destination: "/var/lib/postgresql/data",
			RW:          true,
		}, true, mappings, neverReadable)
		if got.Recommended || got.AccessMode != v1.DockerMount_ACCESS_NEEDS_MOUNT || got.ResolvedPath != "" {
			t.Fatalf("expected ACCESS_NEEDS_MOUNT, got %+v", got)
		}
		if !strings.Contains(got.MountHint, "/var/lib/docker/volumes:/var/lib/docker/volumes:ro") {
			t.Fatalf("expected volume mount hint, got %q", got.MountHint)
		}
	})

	t.Run("unreadable bind inside container reports specific bind hint", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "bind",
			Source:      "/opt/media",
			Destination: "/media",
			RW:          true,
		}, true, mappings, neverReadable)
		if got.AccessMode != v1.DockerMount_ACCESS_NEEDS_MOUNT || !strings.Contains(got.MountHint, "/opt/media:/opt/media:ro") {
			t.Fatalf("expected bind mount hint, got %+v", got)
		}
	})

	t.Run("mapped rw bind resolves directly", func(t *testing.T) {
		got := ClassifyMount(MountPoint{
			Type:        "bind",
			Source:      "/srv/app/data",
			Destination: "/data",
			RW:          true,
		}, true, mappings, alwaysReadable)
		if !got.Recommended || got.AccessMode != v1.DockerMount_ACCESS_DIRECT || got.ResolvedPath != "/userdata/app/data" {
			t.Fatalf("expected direct translated path, got %+v", got)
		}
	})
}

func TestProbeReadableRegularAndDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ok.txt")
	if err := os.WriteFile(file, []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}
	if !ProbeReadable(dir) {
		t.Fatalf("expected dir to be readable")
	}
	if !ProbeReadable(file) {
		t.Fatalf("expected regular file to be readable")
	}
	if ProbeReadable(filepath.Join(dir, "missing")) {
		t.Fatalf("expected missing path not readable")
	}
}

func TestIsDatabaseImage(t *testing.T) {
	cases := []struct {
		image string
		want  bool
	}{
		{"postgres:16-alpine", true},
		{"ghcr.io/immich-app/postgres:14-vectorchord@sha256:1234", true},
		{"localhost:5000/redis:7", true},
		{"mariadb:11", true},
		{"mongo:7", true},
		{"nginx:latest", false},
		{"ghcr.io/garethgeorge/backrest:latest", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsDatabaseImage(tc.image); got != tc.want {
			t.Errorf("IsDatabaseImage(%q) = %v, want %v", tc.image, got, tc.want)
		}
	}
}

func TestSelectEffectiveMounts(t *testing.T) {
	mounts := []*v1.DockerMount{
		{Destination: "/data", Recommended: true, AccessMode: v1.DockerMount_ACCESS_DIRECT, ResolvedPath: "/srv/data"},
		{Destination: "/unreadable-vol", Recommended: false, AccessMode: v1.DockerMount_ACCESS_NEEDS_MOUNT, MountHint: "Mount /var/lib/docker/volumes:/var/lib/docker/volumes:ro"},
		{Destination: "/ro-cfg", Recommended: false, AccessMode: v1.DockerMount_ACCESS_DIRECT, ResolvedPath: "/srv/ro"},
		{Destination: "/tmp", Recommended: false, AccessMode: v1.DockerMount_ACCESS_UNAVAILABLE},
	}

	autoGot := SelectEffectiveMounts(&v1.DockerContainerTarget{
		AutoSyncMounts:            true,
		ExcludedMountDestinations: []string{"/unreadable-vol"},
		MountDestinations:         []string{"/ro-cfg"},
	}, mounts)
	if len(autoGot) != 2 || autoGot[0].Destination != "/data" || autoGot[1].Destination != "/ro-cfg" {
		t.Fatalf("unexpected auto-sync selection: %+v", autoGot)
	}

	manualGot := SelectEffectiveMounts(&v1.DockerContainerTarget{
		AutoSyncMounts:    false,
		MountDestinations: []string{"/unreadable-vol", "/ro-cfg", "/tmp"},
	}, mounts)
	if len(manualGot) != 1 || manualGot[0].Destination != "/ro-cfg" {
		t.Fatalf("unexpected manual selection (must skip ACCESS_NEEDS_MOUNT): %+v", manualGot)
	}
}

func TestParseSelfContainerID(t *testing.T) {
	const cid = "25f07b0b6b18f137cb60ba7a76faae38a79af6e2620b3ae1e454d9389464e955"

	t.Run("mountinfo ignores host docker shm and overlay lines", func(t *testing.T) {
		hostMountInfo := strings.Join([]string{
			"40 1 253:2 / / rw,noatime - ext4 /dev/vda2 rw",
			"510 40 0:74 / /var/lib/docker/containers/" + cid + "/mounts/shm rw,nosuid - tmpfs shm rw",
			"511 40 0:75 / /var/lib/docker/overlay2/" + cid + "/merged rw,relatime - overlay overlay rw",
			"512 40 0:76 /var/lib/docker/containers/" + cid + "/mounts/shm /run/docker/netns/abc rw - tmpfs shm rw",
		}, "\n")
		if got := parseSelfContainerIDFromMountInfo(hostMountInfo); got != "" {
			t.Fatalf("expected empty container ID for host mountinfo, got %q", got)
		}
	})

	t.Run("mountinfo detects docker cgroup v2 container from /etc/hostname", func(t *testing.T) {
		contMountInfo := strings.Join([]string{
			"487 229 0:61 / / rw,relatime - overlay overlay rw",
			"496 487 253:2 /var/lib/docker/containers/" + cid + "/hostname /etc/hostname rw,noatime - ext4 /dev/vda2 rw",
			"497 487 253:2 /var/lib/docker/containers/" + cid + "/hosts /etc/hosts rw,noatime - ext4 /dev/vda2 rw",
		}, "\n")
		if got := parseSelfContainerIDFromMountInfo(contMountInfo); got != cid {
			t.Fatalf("expected %q, got %q", cid, got)
		}
	})

	t.Run("mountinfo detects podman container from /etc/hosts", func(t *testing.T) {
		podmanMountInfo := "497 487 253:2 /var/lib/containers/storage/overlay-containers/" + cid + "/userdata/hosts /etc/hosts rw - ext4 /dev/vda2 rw\n"
		if got := parseSelfContainerIDFromMountInfo(podmanMountInfo); got != cid {
			t.Fatalf("expected %q, got %q", cid, got)
		}
	})

	t.Run("cgroup parses v1, systemd docker scope, and podman scope", func(t *testing.T) {
		cases := []struct {
			name string
			data string
			want string
		}{
			{"v1 docker", "11:memory:/docker/" + cid + "\n", cid},
			{"systemd docker scope", "0::/system.slice/docker-" + cid + ".scope\n", cid},
			{"podman scope", "0::/machine.slice/libpod-" + cid + ".scope\n", cid},
			{"host user slice", "0::/user.slice/user-1000.slice/session-1.scope\n", ""},
			{"container cgroup v2 root", "0::/\n", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := parseSelfContainerIDFromCgroup(tc.data); got != tc.want {
					t.Fatalf("parseSelfContainerIDFromCgroup() = %q, want %q", got, tc.want)
				}
			})
		}
	})
}
