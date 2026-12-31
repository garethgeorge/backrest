# Docker Container Backups

Backrest supports discovering Docker containers, backing up their persistent volumes and bind mounts directly in place with `restic`, and optionally orchestrating container stop/start or pause/unpause lifecycle hooks around snapshots.

## Overview

- **Multi-container plans:** Group one or more containers (for example, an entire Docker Compose stack) into a single backup plan with per-container mount selection.
- **Zero-copy direct backups:** Backrest never copies or stages container volume contents into temporary directories. Only mounts directly readable on disk are backed up.
- **Read-only by default:** Container discovery, mount inspection, and syncing use read-only Docker Engine `GET` requests.
- **Event-driven sync:** Backrest inspects containers on startup, subscribes to the Docker Engine `/events` stream, and schedules a debounced sync 30 seconds after relevant container lifecycle events (plus a manual **Refresh** button in the **Containers** sidebar section).
- **Auto-sync mounts:** Each container target can enable **Auto-sync mounts** to automatically include newly attached persistent mounts while respecting explicit exclusions and preserving cached paths when a container is temporarily offline.

## Recommended Docker Compose Setup

When running Backrest itself in Docker, grant read-only access to the Docker socket, Docker volumes directory, and any host bind-mount trees used by the containers you want to back up:

```yaml
services:
  backrest:
    image: ghcr.io/garethgeorge/backrest:latest
    container_name: backrest
    hostname: backrest
    volumes:
      - ./backrest/data:/data
      - ./backrest/config:/config
      - ./backrest/cache:/cache
      - ./backrest/tmp:/tmp
      # Read-only Docker socket for discovery & event sync.
      # Change `:ro` to `:rw` only if you enable Docker Stop/Pause lifecycle hooks.
      - /var/run/docker.sock:/var/run/docker.sock:ro
      # Read-only access to Docker named volumes for zero-copy backups.
      - /var/lib/docker/volumes:/var/lib/docker/volumes:ro
      # Optional: expose host bind-mount trees so Backrest can read container bind mounts.
      # Backrest translates remapped destinations (e.g. /srv:/userdata:ro) automatically.
      - /srv:/srv:ro
    environment:
      - BACKREST_DATA=/data
      - BACKREST_CONFIG=/config/config.json
      - XDG_CACHE_HOME=/cache
      - TMPDIR=/tmp
    ports:
      - "9898:9898"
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

If you need application-consistent cold backups (for example stopping or pausing a service during snapshot creation), Backrest provides a built-in **`Docker Lifecycle` hook action** (`actionDockerLifecycle`) that talks directly to the Docker Engine HTTP API — no shell wrapper or `docker` CLI binary is required inside the Backrest container.

Each paired lifecycle hook runs on `EDGE_ENTER` and restores on `EDGE_EXIT` for a single concrete scope (`SCOPE_TASK_BACKUP`, `SCOPE_FLOW`, or `SCOPE_TASK_RESTORE`). Choosing `SCOPE_FLOW` keeps containers stopped, paused, or started across the entire flow (including follow-up indexing and forget operations), whereas `SCOPE_TASK_BACKUP` brackets only the backup task itself.

Supported modes:

- `MODE_STOP_AND_RESTART` (with configurable `stop_timeout_seconds`, defaulting to 10s)
- `MODE_PAUSE_AND_UNPAUSE`
- `MODE_START_AND_STOP` (starts stopped containers on enter and stops them on exit)

::: warning Read-Write Socket Required for Lifecycle Hooks
Built-in Docker lifecycle hooks send `POST` requests to stop, start, pause, or unpause containers. Make sure `/var/run/docker.sock` is mounted without `:ro` (read-write) if you add these hooks; discovery-only plans can keep `:ro`.
:::

Key safety and behavior details:

- **Stateful per-scope restore (`only_restore_affected`):** Tracks which containers were actually stopped, paused, or started on `EDGE_ENTER` so unaffected containers are left untouched on `EDGE_EXIT`, restores affected containers in reverse order, and rolls back mid-batch failures.
- **Dynamic plan targeting:** Leave **Target Containers** empty on a Docker lifecycle hook to automatically follow the plan's configured container list as containers are added or removed, or specify an explicit list of container names.
- **Self-container protection:** Backrest detects its own container ID and refuses to stop or pause itself, logging a warning and skipping its own container instead of interrupting the backup mid-flight.

::: tip Databases
For databases such as PostgreSQL, MySQL/MariaDB, or Redis, `Stop / Restart` hooks provide crash-consistent cold file backups with brief downtime. If you need zero-downtime hot backups, keep the container running and use a [Command hook](./hooks) (`pg_dump`, `mysqldump`, etc.) instead.
:::

## Platform Notes

- **Native Linux Hosts:** Works both when Backrest runs as a container (with `docker.sock:ro`, `/var/lib/docker/volumes:ro`, and bind-mount paths mounted `:ro`) and when Backrest runs natively on the host with permission to read the Docker socket and volume/bind directories.
- **Docker Desktop (macOS / Windows):** Containers run inside Docker Desktop's Linux VM, so named volumes inside `/var/lib/docker/volumes` are typically directly accessible only when Backrest itself runs as a container in Docker Desktop, or when data uses shared host bind mounts. Windows named pipes (`npipe:////./pipe/docker_engine`) are supported by default for native Windows installs, and `DOCKER_HOST` can override the endpoint (`tcp://`, `http://`, or `unix://`).

## Restoring Docker Volumes and Compose Stacks

When restoring container data from a snapshot or moving a Docker Compose stack to a new host, keep these volume and configuration details in mind:

- **Read-only mounts and staging restores:** The recommended Compose setup above mounts `/var/lib/docker/volumes` and host bind trees (for example, `/srv`) with `:ro`. Restoring directly into a `:ro` path with **Restore to path** ([Restore Files](../introduction/restore-files)) fails. Stop the target containers, restore into a writable staging directory on the host, and move or sync the files into place (or temporarily mount the target destination `:rw` during restore).
- **Named volumes and Compose project names:** Docker Compose stores named volumes under `/var/lib/docker/volumes/<project>_<volume>/_data`, where `<project>` defaults to the Compose directory name unless `COMPOSE_PROJECT_NAME`, top-level `name:`, or an explicit volume `name:` is configured. On a new host, pre-create the target named volumes (`docker compose create` or `docker volume create`) before copying restored `_data` contents into the volume mountpoint (`docker volume inspect <volume>`), so Compose does not create empty `<newproject>_<volume>` volumes on startup.
- **Bind-mount ownership:** Preserve numeric ownership and permissions when copying restored bind mounts to the host (for example, `rsync -a` or `tar -xp`) so containers running as non-root UIDs/GIDs can read and write their data.
- **Database dumps from Command hooks:** If backups used a [Command hook](./hooks) (`pg_dump`, `mysqldump`, etc.) instead of `Stop / Start` hooks, restoring the snapshot only puts the dump file back on disk. Start the database service with a clean data directory and import the dump into the running database.
- **Migrating Backrest configuration:** Copy your backed-up `config.json` to the new host's `BACKREST_CONFIG` path (preserving the same `instance` ID so snapshots remain grouped under the same instance) before starting Backrest, then click **Index Snapshots** in the repository view to load existing snapshots from the repository.
