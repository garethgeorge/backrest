package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	apicon "github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

// ErrContainerNotFound is returned when the Docker Engine API responds with 404 for a container.
var ErrContainerNotFound = errors.New("docker container not found")

// ErrEventsUnsupported is returned when the Docker daemon or socket proxy forbids or lacks /events.
var ErrEventsUnsupported = errors.New("docker events endpoint unavailable")

const defaultAPITimeout = 30 * time.Second

// VersionInfo models the subset of Docker's GET /version response needed for diagnostics.
type VersionInfo struct {
	Version    string
	APIVersion string
	OS         string
	Arch       string
}

// ContainerSummary models an entry from GET /containers/json.
type ContainerSummary struct {
	ID     string
	Names  []string
	Image  string
	State  string
	Status string
	Labels map[string]string
	Mounts []MountPoint
}

// ContainerInspect models the subset of GET /containers/{id}/json used by Backrest.
type ContainerInspect struct {
	ID     string
	Name   string
	State  ContainerState
	Config ContainerConfig
	Mounts []MountPoint
}

// ContainerState holds container runtime state from inspect.
type ContainerState struct {
	Status     string
	Running    bool
	Paused     bool
	Restarting bool
	OOMKilled  bool
	Dead       bool
	ExitCode   int
}

// ContainerConfig holds container config metadata from inspect.
type ContainerConfig struct {
	Hostname string
	Image    string
	Labels   map[string]string
}

// MountPoint models a container mount entry from Docker summary or inspect payloads.
type MountPoint struct {
	Type        string
	Name        string
	Source      string
	Destination string
	Driver      string
	Mode        string
	RW          bool
	Propagation string
}

// Client wraps github.com/moby/moby/client for Docker Engine discovery and optional lifecycle hooks.
type Client struct {
	api     *moby.Client
	initErr error
}

// NewClientFromEnv constructs a Client configured from Docker environment variables
// (DOCKER_HOST, DOCKER_TLS_VERIFY, DOCKER_CERT_PATH, DOCKER_API_VERSION) or the platform default socket.
func NewClientFromEnv() *Client {
	api, err := moby.New(moby.FromEnv)
	if err != nil {
		return &Client{initErr: err}
	}
	return &Client{api: api}
}

// NewClientWithHTTP builds a Client backed by an injected *http.Client and base URL (intended for tests).
func NewClientWithHTTP(httpClient *http.Client, baseURL string) *Client {
	var hc http.Client
	if httpClient != nil {
		hc = *httpClient
	}
	hc.Timeout = 0 // Do not time out streaming /events responses; unary RPCs enforce per-call timeouts.

	api, err := moby.New(
		moby.WithHTTPClient(&hc),
		moby.WithHost(strings.TrimRight(baseURL, "/")),
		moby.WithAPIVersion(moby.MaxAPIVersion),
	)
	if err != nil {
		return &Client{initErr: err}
	}
	return &Client{api: api}
}

// Close releases any idle connections held by the underlying Docker client.
func (c *Client) Close() error {
	if c == nil || c.api == nil {
		return nil
	}
	return c.api.Close()
}

func (c *Client) checkReady() error {
	if c == nil {
		return errors.New("docker client is nil")
	}
	if c.initErr != nil {
		return c.initErr
	}
	if c.api == nil {
		return errors.New("docker client is not initialized")
	}
	return nil
}

// NormalizeContainerName strips any leading '/' characters from a Docker container name.
func NormalizeContainerName(name string) string {
	return validationutil.NormalizeContainerName(name)
}

func validateContainerRef(idOrName string) (string, error) {
	ref, err := validationutil.ValidateContainerName(idOrName)
	if err != nil {
		return "", fmt.Errorf("invalid docker container reference %q", idOrName)
	}
	return ref, nil
}

// ShortID returns the 12-character short Docker ID prefix when available.
func ShortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// Ping verifies connectivity to the Docker daemon and retrieves version info.
func (c *Client) Ping(ctx context.Context) (*VersionInfo, error) {
	if err := c.checkReady(); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()

	res, err := c.api.ServerVersion(callCtx, moby.ServerVersionOptions{})
	if err != nil {
		return nil, err
	}
	return &VersionInfo{
		Version:    res.Version,
		APIVersion: res.APIVersion,
		OS:         res.Os,
		Arch:       res.Arch,
	}, nil
}

// ListContainers returns all containers when all is true, or running containers otherwise.
func (c *Client) ListContainers(ctx context.Context, all bool) ([]ContainerSummary, error) {
	if err := c.checkReady(); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()

	res, err := c.api.ContainerList(callCtx, moby.ContainerListOptions{All: all})
	if err != nil {
		return nil, err
	}
	out := make([]ContainerSummary, 0, len(res.Items))
	for _, item := range res.Items {
		out = append(out, ContainerSummary{
			ID:     item.ID,
			Names:  item.Names,
			Image:  item.Image,
			State:  string(item.State),
			Status: item.Status,
			Labels: item.Labels,
			Mounts: convertMounts(item.Mounts),
		})
	}
	return out, nil
}

// InspectContainer returns detailed inspection metadata for a container ID or name.
func (c *Client) InspectContainer(ctx context.Context, idOrName string) (*ContainerInspect, error) {
	if err := c.checkReady(); err != nil {
		return nil, err
	}
	ref, err := validateContainerRef(idOrName)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()

	res, err := c.api.ContainerInspect(callCtx, ref, moby.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %w", ErrContainerNotFound, err)
		}
		return nil, err
	}

	out := &ContainerInspect{
		ID:     res.Container.ID,
		Name:   res.Container.Name,
		Mounts: convertMounts(res.Container.Mounts),
	}
	if res.Container.State != nil {
		out.State = ContainerState{
			Status:     string(res.Container.State.Status),
			Running:    res.Container.State.Running,
			Paused:     res.Container.State.Paused,
			Restarting: res.Container.State.Restarting,
			OOMKilled:  res.Container.State.OOMKilled,
			Dead:       res.Container.State.Dead,
			ExitCode:   res.Container.State.ExitCode,
		}
	}
	if res.Container.Config != nil {
		out.Config = ContainerConfig{
			Hostname: res.Container.Config.Hostname,
			Image:    res.Container.Config.Image,
			Labels:   res.Container.Config.Labels,
		}
	}
	return out, nil
}

// WatchContainerEvents streams container lifecycle events from GET /events and calls onEvent on each event.
// It returns ErrEventsUnsupported when /events returns 403, 404, or 405, and io.EOF if the stream closes cleanly.
func (c *Client) WatchContainerEvents(ctx context.Context, onEvent func()) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	filters := make(moby.Filters).
		Add("type", "container").
		Add("event", "create", "destroy", "start", "stop", "die", "rename", "update")

	res := c.api.Events(ctx, moby.EventsListOptions{Filters: filters})
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-res.Err:
			if !ok || err == nil || errors.Is(err, io.EOF) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return io.EOF
			}
			if cerrdefs.IsPermissionDenied(err) || cerrdefs.IsNotFound(err) || cerrdefs.IsNotImplemented(err) || strings.Contains(err.Error(), "405") {
				return fmt.Errorf("%w: %w", ErrEventsUnsupported, err)
			}
			return err
		case _, ok := <-res.Messages:
			if !ok {
				return io.EOF
			}
			if onEvent != nil {
				onEvent()
			}
		}
	}
}

// StopContainer gracefully stops a container.
func (c *Client) StopContainer(ctx context.Context, idOrName string, timeoutSeconds int) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	ref, err := validateContainerRef(idOrName)
	if err != nil {
		return err
	}
	if timeoutSeconds <= 0 {
		timeoutSeconds = 10
	}
	callTimeout := max(defaultAPITimeout, time.Duration(timeoutSeconds)*time.Second+15*time.Second)
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	_, err = c.api.ContainerStop(callCtx, ref, moby.ContainerStopOptions{Timeout: &timeoutSeconds})
	return wrapLifecycleErr(err)
}

// StartContainer starts a stopped container.
func (c *Client) StartContainer(ctx context.Context, idOrName string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	ref, err := validateContainerRef(idOrName)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()

	_, err = c.api.ContainerStart(callCtx, ref, moby.ContainerStartOptions{})
	return wrapLifecycleErr(err)
}

// PauseContainer pauses a running container.
func (c *Client) PauseContainer(ctx context.Context, idOrName string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	ref, err := validateContainerRef(idOrName)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()

	_, err = c.api.ContainerPause(callCtx, ref, moby.ContainerPauseOptions{})
	return wrapLifecycleErr(err)
}

// UnpauseContainer unpauses a paused container.
func (c *Client) UnpauseContainer(ctx context.Context, idOrName string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	ref, err := validateContainerRef(idOrName)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()

	_, err = c.api.ContainerUnpause(callCtx, ref, moby.ContainerUnpauseOptions{})
	return wrapLifecycleErr(err)
}

func convertMounts(mounts []apicon.MountPoint) []MountPoint {
	if len(mounts) == 0 {
		return nil
	}
	out := make([]MountPoint, len(mounts))
	for i, mp := range mounts {
		out[i] = MountPoint{
			Type:        string(mp.Type),
			Name:        mp.Name,
			Source:      mp.Source,
			Destination: mp.Destination,
			Driver:      mp.Driver,
			Mode:        mp.Mode,
			RW:          mp.RW,
			Propagation: string(mp.Propagation),
		}
	}
	return out
}

func wrapLifecycleErr(err error) error {
	if err == nil {
		return nil
	}
	if cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %w", ErrContainerNotFound, err)
	}
	if cerrdefs.IsPermissionDenied(err) {
		return fmt.Errorf("%w (Docker lifecycle actions require read-write Docker socket access)", err)
	}
	return err
}
