# Docker Container Backups

Backrest supports discovering Docker containers, backing up their persistent volumes and bind mounts directly in place with `restic`, and optionally orchestrating container stop/start or pause/unpause lifecycle hooks around snapshots.

## Overview

- **Multi-container plans:** Group one or more containers (for example, an entire Docker Compose stack) into a single backup plan with per-container mount selection.
- **Zero-copy direct backups:** Backrest never copies or stages container volume contents into temporary directories. Only mounts directly readable on disk are backed up.
- **Read-only discovery via socket proxy:** Container discovery, mount inspection, and syncing only need Docker Engine `GET` requests (`/version`, `/_ping`, `/containers/...`, `/events`), which should be enforced with a filtering socket proxy rather than mounting `/var/run/docker.sock` directly.
- **Event-driven sync:** Backrest inspects containers on startup, subscribes to the Docker Engine `/events` stream, and schedules a debounced sync 30 seconds after relevant container lifecycle events (plus a manual **Refresh** button in the **Containers** sidebar section).
- **Auto-sync mounts:** Each container target can enable **Auto-sync mounts** to automatically include newly attached persistent mounts while respecting explicit exclusions and preserving cached paths when a container is temporarily offline.

## Recommended Docker Compose Setup

When running Backrest itself in Docker, mount Docker volumes and host bind-mount trees **read-only (`:ro`)**, and avoid exposing the raw Docker socket directly to Backrest.

::: warning `/var/run/docker.sock:ro` Does Not Restrict the Docker API
Mounting `/var/run/docker.sock:/var/run/docker.sock:ro` **does not** enforce read-only Docker API access: Linux `:ro` bind mounts do not block `connect()` on Unix domain sockets, so a compromised Backrest process can still issue `POST` requests (including container creation/exec, which is equivalent to host root).

Use a filtering socket proxy (such as `lscr.io/linuxserver/socket-proxy` or `tecnativa/docker-socket-proxy` with `CONTAINERS=1`, `EVENTS=1`, and `POST=0`) and point Backrest at it with `DOCKER_HOST`. Only enable write operations (or mount the socket directly) if you explicitly understand the host-root trust boundary and need Docker lifecycle hooks.
:::

```yaml
services:
  docker-socket-proxy:
    image: lscr.io/linuxserver/socket-proxy:latest
    container_name: backrest-docker-proxy
    environment:
      - CONTAINERS=1
      - EVENTS=1
      - INFO=1
      - POST=0
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs:
      - /run
    restart: unless-stopped

  backrest:
    image: ghcr.io/garethgeorge/backrest:latest
    container_name: backrest
    hostname: backrest
    depends_on:
      - docker-socket-proxy
    volumes:
      - ./backrest/data:/data
      - ./backrest/config:/config
      - ./backrest/cache:/cache
      - ./backrest/tmp:/tmp
      # Read-only access to Docker named volumes for zero-copy backups.
      - /var/lib/docker/volumes:/var/lib/docker/volumes:ro
      # Optional: expose host bind-mount trees so Backrest can read container bind mounts.
      # Backrest translates remapped destinations (e.g. /srv:/userdata:ro) automatically.
      - /srv:/srv:ro
      # Dedicated writable target for restores (mount with nosuid,nodev on the host if possible).
      - ./backrest/restore:/restore
    environment:
      - BACKREST_DATA=/data
      - BACKREST_CONFIG=/config/config.json
      - XDG_CACHE_HOME=/cache
      - TMPDIR=/tmp
      - DOCKER_HOST=tcp://docker-socket-proxy:2375
      - BACKREST_SECURITY_PROFILE=hardened
    ports:
      - "127.0.0.1:9898:9898"
    restart: unless-stopped
```

::: tip Custom Docker Data Root or Non-Default Socket
If your Docker daemon uses a custom `data-root` (instead of `/var/lib/docker`), mount `<data-root>/volumes:/var/lib/docker/volumes:ro` or expose `<data-root>/volumes` at the matching path inside the Backrest container.

You can also point Backrest at a non-default socket, Docker socket proxy, or TLS TCP endpoint with `DOCKER_HOST`, `DOCKER_TLS_VERIFY`, and `DOCKER_CERT_PATH`.
:::

## Mount Access Modes

In the plan editor, Backrest classifies each container mount into one of three access modes:

- **Direct:** Backrest can directly read the underlying host or volume path on disk (including translated bind mounts inside a Backrest container). Only `Direct` mounts can be selected and backed up.
- **Needs mount access:** The mount exists on the Docker host (for example a named volume in `/var/lib/docker/volumes/...`), but Backrest cannot read it from its own filesystem. The UI disables selection and shows the exact mount instruction needed (plus a plan-level warning banner if an online container has zero directly readable mounts).
- **Unavailable:** Ephemeral or special paths that are skipped for safety (`tmpfs`, `.sock` Unix sockets, `/proc`, `/sys`, `/dev`, FIFOs, and device nodes).

## Container Lifecycle Hooks

If you need application-consistent cold backups (for example stopping or pausing a service during snapshot creation), Backrest provides a built-in **`Docker` hook action** (`Hook.ActionDocker`) that talks directly to the Docker Engine HTTP API — no shell wrapper or `docker` CLI binary is required inside the Backrest container.

Supported actions:

- `ACTION_STOP` / `ACTION_START` (with configurable `stop_timeout_seconds`, defaulting to 10s)
- `ACTION_PAUSE` / `ACTION_UNPAUSE`

::: warning Socket Access Required for Lifecycle Hooks
Built-in Docker lifecycle hooks send `POST` requests to stop, start, pause, or unpause containers. This requires allowing `POST` requests through your socket proxy (for example `POST=1` + `ALLOW_STOP=1`, `ALLOW_START=1` in a filtering proxy, or direct socket access) and `BACKREST_SECURITY_ALLOW=docker_write` when using `BACKREST_SECURITY_PROFILE=hardened`. Keep `POST=0` when you only use container discovery and backups. Note that mounting `/var/run/docker.sock` directly with `:ro` does not prevent `POST` requests.
:::

Key safety and behavior details:

- **Stateful per-run restore (`only_restore_affected`):** When enabled (default for the modal presets), `ACTION_START` and `ACTION_UNPAUSE` only restart or unpause containers that were actually stopped or paused by Backrest earlier in the same backup flow. Containers that were already stopped remain stopped, and affected containers are restored in reverse order. Mid-batch stop/pause failures automatically roll back already-affected containers.
- **Dynamic plan targeting:** Leave **Target Containers** empty on a Docker hook to automatically follow the plan's configured container list as containers are added or removed, or specify an explicit list of container names.
- **Self-container protection:** Backrest detects its own container ID and refuses to stop or pause itself, logging a warning and skipping its own container instead of interrupting the backup mid-flight.

::: tip Databases
For databases such as PostgreSQL, MySQL/MariaDB, or Redis, `Stop / Start` hooks provide crash-consistent cold file backups with brief downtime. If you need zero-downtime hot backups, keep the container running and use a [Command hook](./hooks) (`pg_dump`, `mysqldump`, etc.) instead.
:::

## Platform Notes

- **Native Linux Hosts:** Works both when Backrest runs as a container (with a filtering Docker socket proxy, `/var/lib/docker/volumes:ro`, and bind-mount paths mounted `:ro`) and when Backrest runs natively on the host with permission to read the Docker socket and volume/bind directories.
- **Docker Desktop (macOS / Windows):** Containers run inside Docker Desktop's Linux VM, so named volumes inside `/var/lib/docker/volumes` are typically directly accessible only when Backrest itself runs as a container in Docker Desktop, or when data uses shared host bind mounts. Windows named pipes (`npipe:////./pipe/docker_engine`) are supported by default for native Windows installs, and `DOCKER_HOST` can override the endpoint (`tcp://`, `http://`, or `unix://`).
