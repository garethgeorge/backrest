package docker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestDockerDaemonIntegration(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not installed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := NewClientFromEnv()
	if _, err := client.Ping(ctx); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}

	imgOut, err := exec.CommandContext(ctx, "docker", "images", "-q", "--no-trunc").Output()
	if err != nil {
		t.Skipf("unable to list docker images: %v", err)
	}
	var baseImage string
	for _, line := range strings.Split(strings.TrimSpace(string(imgOut)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			baseImage = line
			break
		}
	}
	if baseImage == "" {
		t.Skip("no local docker image available for integration test")
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	containerName := "backrest-test-" + suffix
	volumeName := "backrest-vol-" + suffix
	bindDir := t.TempDir()
	bindFile := filepath.Join(bindDir, "hello.txt")
	if err := os.WriteFile(bindFile, []byte("from-bind"), 0644); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.CommandContext(ctx, "docker", "volume", "create", volumeName).CombinedOutput(); err != nil {
		t.Fatalf("docker volume create: %v (%s)", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "volume", "rm", "-f", volumeName).Run()
	})

	if out, err := exec.CommandContext(ctx, "docker", "create",
		"--name", containerName,
		"-v", bindDir+":/binddata:rw",
		"-v", volumeName+":/voldata:rw",
		baseImage,
	).CombinedOutput(); err != nil {
		t.Fatalf("docker create: %v (%s)", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", containerName).Run()
	})

	mgr := NewManager(client, nil, nil)
	resp := mgr.ListContainers(ctx, true)
	if !resp.Available {
		t.Fatalf("expected daemon available, got error %q", resp.Error)
	}

	var found *v1.DockerContainer
	for _, c := range resp.Containers {
		if c.Name == containerName {
			found = c
			break
		}
	}
	if found == nil {
		t.Fatalf("created container %q not found in discovery response", containerName)
	}
	if len(found.Mounts) < 2 {
		t.Fatalf("expected at least 2 mounts, got %+v", found.Mounts)
	}

	var bindFound, volNeedsMount bool
	for _, mt := range found.Mounts {
		if mt.Destination == "/binddata" && mt.AccessMode == v1.DockerMount_ACCESS_DIRECT {
			bindFound = true
		}
		if mt.Destination == "/voldata" {
			// When /var/lib/docker/volumes is root-owned (typical non-root install), expect ACCESS_NEEDS_MOUNT with hint.
			if mt.AccessMode == v1.DockerMount_ACCESS_NEEDS_MOUNT {
				volNeedsMount = mt.MountHint != ""
			} else if mt.AccessMode == v1.DockerMount_ACCESS_DIRECT {
				volNeedsMount = true
			}
		}
	}
	if !bindFound || !volNeedsMount {
		t.Fatalf("unexpected mount classification on live daemon: %+v", found.Mounts)
	}

	plan := &v1.Plan{
		Id:   "docker-" + containerName,
		Repo: "local",
		Docker: &v1.DockerPlanConfig{
			Containers: []*v1.DockerContainerTarget{
				{
					ContainerName:  containerName,
					AutoSyncMounts: true,
				},
			},
		},
	}
	prep, err := mgr.PrepareBackup(ctx, plan, false)
	if err != nil {
		t.Fatalf("PrepareBackup() error = %v", err)
	}
	if prep.Cleanup != nil {
		_ = prep.Cleanup()
	}

	if len(prep.Paths) < 1 || prep.Paths[0] != bindDir {
		t.Fatalf("expected direct bind path %q in %v", bindDir, prep.Paths)
	}
}
