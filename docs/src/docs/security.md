# Security Model & Hardening

Backrest orchestrates `restic` (and optionally `rustic`) on your files and repositories. Because backups often need read access across many directories, security misconfigurations or compromised credentials can carry significant blast radius.

This guide documents Backrest's built-in security profiles, capability gates, flag/environment allowlists, Linux process sandboxing, operator-only path controls, Docker deployment hardening, and backend storage protections.

## How Security Policy Works

Security policy is set at startup via CLI flags or environment variables — it cannot be edited from the Web UI or weakened through `config.json`.

At a high level, Backrest layers four protections:

1. **Authentication & sessions:** Fresh installations require authentication by default until you create users or explicitly disable it, and changing a user's password immediately invalidates their existing sessions.
2. **Security profiles & capability gates:** Choose from three built-in profiles (`permissive`, `hardened`, or `strict`) and override individual capabilities as needed. Restrictions are enforced on both configuration changes (including Web UI saves and multihost sync) and execution time (backups, restores, hooks, and secret reads).
3. **Path confinement & safe restores:** Restrict which directories can be backed up, browsed, or written to, with built-in exclusions for sensitive system and Backrest state directories. In Linux containers, Backrest automatically scopes access to your mounted volumes, and restores always require a new, non-existent target path so existing files cannot be overwritten.
4. **Subprocess sandboxing & flag/env allowlists:** Under hardened profiles, custom engine flags and environment variables are restricted to safe allowlists. On Linux, `restic` and `rustic` run under Landlock filesystem confinement (read-only on backup sources, read-write only on cache, temporary storage, local repos, or a newly created empty restore target) and a kernel `seccomp-bpf` no-fork sandbox that blocks spawning child processes.

## Security Profiles

Configure the active profile with `--security-profile` or `BACKREST_SECURITY_PROFILE`:

| Capability | `permissive` (default) | `hardened` (recommended) | `strict` | Controls |
| --- | :---: | :---: | :---: | --- |
| `command_hooks` | Allowed | **Denied** | **Denied** | Execution and Web UI creation of command/shell hooks |
| `notification_hooks` | Allowed | Allowed | **Denied** | Discord / Gotify / Slack / Shoutrrr / Healthchecks / Telegram hooks |
| `docker_read` | Allowed | Allowed | **Denied** | Docker container discovery, `/events` watch, and container mount resolution |
| `docker_write` | Allowed | **Denied** | **Denied** | Docker container stop / start / pause / unpause lifecycle hooks |
| `run_command` | Allowed | **Denied** | **Denied** | Arbitrary restic CLI subcommands via the Web UI "Run Command" menu and API |
| `unrestricted_flags` | Allowed | **Denied** | **Denied** | Arbitrary repo/backup CLI flags and non-allowlisted OpenDAL backends |
| `unsandboxed_exec` | Allowed | **Denied** | **Denied** | Disables Linux kernel sandboxing (`seccomp-bpf` no-fork filter and Landlock filesystem confinement) |
| `subprocess_backends` | Allowed | **Denied** | **Denied** | Enables subprocess-spawning repository backends (`sftp:`, `rclone:`) while preserving Landlock filesystem confinement |
| `unrestricted_env` | Allowed | **Denied** | **Denied** | Arbitrary repo environment variables (otherwise limited to allowlisted backend credentials & tuning variables) |
| `file_secrets` | Allowed | **Denied** | **Denied** | Unrestricted `${file:...}` secret reads (restricted to `--secret-dirs` / `/run/secrets` / `$CREDENTIALS_DIRECTORY` when denied) |
| `system_paths` | Allowed | **Denied** | **Denied** | Backing up `/proc`, `/sys`, `/dev`, `/etc/shadow`, Backrest state dirs, or filesystem root `/` |
| `unmounted_paths` | Allowed | **Denied** | **Denied** | In Linux containers, allows paths outside user-mounted volumes even when no `--allowed-paths` is set |

::: info Choosing between `hardened` and `strict`
- **`hardened`** stops arbitrary code execution and out-of-scope file access from the Web UI/API while still allowing cloud/local backups, failure notification hooks, and read-only Docker container discovery. When running under default `permissive` without overrides, Backrest checks your loaded config at startup and logs a hint if it is already compatible with `hardened`.
- **`strict`** removes the remaining outbound/host-daemon attack surface (denying all notification hooks and disabling Docker socket reading completely).
:::

::: info Declarative `--external-config` mode
When `--external-config` / `BACKREST_EXTERNAL_CONFIG` is active, `run_command` is automatically disabled regardless of profile unless explicitly re-enabled via `--security-allow=run_command`.
:::

## Startup Flags & Environment Variables

All security settings follow Backrest's standard precedence: **CLI flag > environment variable > profile default**.

| CLI Flag | Environment Variable | Description |
| --- | --- | --- |
| `--security-profile` | `BACKREST_SECURITY_PROFILE` | Profile preset: `permissive` (default), `hardened`, or `strict` |
| `--security-allow` | `BACKREST_SECURITY_ALLOW` | Comma-separated capabilities to enable on top of the selected profile |
| `--security-deny` | `BACKREST_SECURITY_DENY` | Comma-separated capabilities to disable (evaluated after `--security-allow`) |
| `--allowed-paths` | `BACKREST_ALLOWED_PATHS` | Comma-separated allowed root directories for backup sources and path autocomplete |
| `--writable-paths` | `BACKREST_WRITABLE_PATHS` | Comma-separated allowed root directories for restore targets and local repositories |
| `--denied-paths` | `BACKREST_DENIED_PATHS` | Comma-separated paths always denied (overrides `--allowed-paths` and `--writable-paths`) |
| `--secret-dirs` | `BACKREST_SECRET_DIRS` | Extra directories permitted for `${file:...}` references when `file_secrets` is denied |

Example: use `hardened` mode while opting in explicitly to `sftp:` with custom SSH flags (or omit `unrestricted_flags` if your `sftp:`/`rclone:` repo doesn't need custom CLI flags; Landlock filesystem confinement and no-fork on non-SFTP repos remain active), and restrict backup/restore roots:

```bash
backrest \
  --security-profile=hardened \
  --security-allow=subprocess_backends,unrestricted_flags \
  --allowed-paths=/srv/data,/restore \
  --writable-paths=/restore
```

## Flag & Environment Allowlists and SFTP / Rclone

When `unrestricted_flags` is denied (`hardened` and `strict` profiles):
- Backrest parses `Repo.Flags` and `Plan.BackupFlags` with `shlex` and accepts only a safe allowlist of non-exec tuning/filtering flags (`--no-cache`, `--compression`, `--pack-size`, `--limit-upload`, `--limit-download`, `--one-file-system`, `--exclude-caches`, `--exclude`, `--iexclude`, `--glob`, `--iglob`, `--tag`, `--host`, and single-pair `-o`/`--option` settings from an explicit allowlist of non-subprocess backend keys such as `s3.bucket-lookup`, `s3.connections`, `s3.region`, `s3.storage-class`, `azure.access-tier`, `b2.connections`, `gs.*`, `swift.connections`, `rest.connections`, and `local.connections` passed as separate `-o key=value` flags with scalar values). Space-separated value flags cannot take values starting with `-` (use `--flag=-value`).
- Flags that read arbitrary files (`--password-file`, `--files-from`, `--exclude-file`, `--cacert`) or execute external commands (`--password-command`, `--key-command`, `-o sftp.args=...`, `-o sftp.command=...`, `-o rclone.program=...`) are rejected.
- **`sftp:` and `rclone:` repositories** require `subprocess_backends` (`--security-allow=subprocess_backends`) because `restic`/`rustic` must spawn `ssh` or `rclone` child processes. Only `sftp:` and `rclone:` repos omit the kernel no-fork filter (other repositories in the same instance keep it), and Linux Landlock filesystem confinement stays active and inherited by `ssh` and `rclone`. Adding custom flags like `-o sftp.args=...` or `-o rclone.program=...` also requires `unrestricted_flags`.
- **`opendal:fs` / `opendal:local` repositories** (when rustic is enabled) require `OPENDAL_ROOT` to resolve inside `WritablePaths`.

When `unrestricted_env` is denied:
- Only allowlisted backend credential variables (such as `AWS_*` keys/endpoints/region, `B2_ACCOUNT_*`, `AZURE_ACCOUNT_*`, `GOOGLE_PROJECT_ID`, `GOOGLE_ACCESS_TOKEN`, `RESTIC_REST_*`, `OS_*`, safe `OPENDAL_*` except `OPENDAL_ROOT` on non-`fs` backends), `RESTIC_PASSWORD`/`RUSTIC_PASSWORD`, compression/concurrency/Go runtime tuning, proxy variables, and `TZ` are permitted. Dangerous overrides such as `RESTIC_PASSWORD_COMMAND`, `RESTIC_PASSWORD_FILE`, `RESTIC_REPOSITORY`, `LD_PRELOAD`, `PATH`, and `HOME` are rejected.

## Linux Kernel Sandboxing (`seccomp-bpf` + Landlock)

Whenever `unsandboxed_exec` is denied (the default under `hardened` and `strict`, even if `unrestricted_flags` or `subprocess_backends` is enabled), Backrest launches every `restic` and `rustic` invocation through its built-in `--sandbox-exec` wrapper before `execve`:

1. **Locks the thread and sets `PR_SET_NO_NEW_PRIVS`:** Ensures privileges cannot be regained across `execve`.
2. **Landlock filesystem confinement (Linux kernel ≥ 5.13, all architectures):** Applies a per-invocation, least-privilege filesystem ruleset before running the backup engine (skipped gracefully on older kernels where Landlock is unavailable):
   - **Backups:** Backup source directories and files are mounted **read-only**; only an isolated per-invocation temp directory, the engine cache directory, and any local repository directory are writable. Backrest's own config/data directories are unreadable.
   - **Restores:** Only an empty, newly created restore target directory (plus cache/temp) is writable — existing user files and backup source trees remain unreadable or strictly read-only.
   - **Inherited by subprocesses:** Because Landlock rules cannot be dropped across `fork` or `execve`, `ssh` and `rclone` (for `subprocess_backends`) remain confined to the exact same read-only/restore-target filesystem boundary.
3. **`seccomp-bpf` no-fork filter (Linux `amd64` and `arm64`, all non-`sftp:`/non-`rclone:` repos):** Installs a permanent syscall filter that:
   - Returns `ENOSYS` for `clone3` (forcing Go/libc to use `clone`)
   - Allows OS thread creation (`clone` with `CLONE_THREAD` set) so multi-threaded backup/prune operations run normally
   - Returns `EPERM` (`Operation not permitted`) for `fork`, `vfork`, `ptrace`, and any `clone` call without `CLONE_THREAD`

Even if an allowlist bug or external subprocess attempts to write outside the restore target or access Backrest internals, the Linux kernel refuses it.

## Path Controls & Container Auto-Scoping

### Default System & Internal Exclusions
When `system_paths` is denied (`hardened` and `strict` profiles), Backrest rejects:
- The filesystem root (`/`) as a backup or restore path
- `/proc`, `/sys`, `/dev`, `/run/secrets`, `/var/run/secrets`, `/etc/shadow`, `/etc/gshadow` (on Linux/macOS) or `%SystemRoot%\System32\config` (on Windows)
- Backrest's own data, config, SSH (`.backrest-ssh`), and cache (`XDG_CACHE_HOME`) directories — as well as strict ancestor directories that encompass them
- Any symlink (including dangling symlinks) whose canonical target resolves outside the allowed or writable roots

Allowing a broad parent directory (for example `--allowed-paths=/etc`) grants subdirectories like `/etc/nginx` while keeping nested default exclusions such as `/etc/shadow` blocked unless `/etc/shadow` itself is explicitly listed.

During restore, Backrest verifies that the destination is inside a writable root and does not already exist as a file, directory, or symlink.

### Linux Container Mount Auto-Scoping
When running inside a Linux container (`/.dockerenv`, `/run/.containerenv`, or container cgroup markers) with `unmounted_paths` denied:
- Backrest inspects `/proc/self/mountinfo` at startup to discover mounted volumes, skipping virtual filesystems (`/proc`, `/sys`, `/dev`, `/etc/hosts`, Docker sockets, etc.) and Backrest's own internal state directories.
- If `--allowed-paths` is unset, Backrest automatically scopes backup and UI browse paths to the discovered user mounts.
- If `--writable-paths` is unset, Backrest automatically scopes restores and local repositories strictly to **read-write** user mounts. If all user data mounts are read-only (`:ro`) and no `/restore` volume is mounted writable, restores and new local repositories are denied by default.

## Hardening Docker Deployments

Combine `--security-profile=hardened` with container-level isolation:

1. **Mount backup sources `:ro`:** Mount `/var/lib/docker/volumes` and host bind-mount trees read-only (`:ro`). Even if restic or a hook is compromised, it cannot modify your source data on disk.
2. **Isolate restore destinations:** Provide a single writable mount such as `- ./restore:/restore` (ideally on a host filesystem mounted `nosuid,nodev`). Backrest never overwrites an existing file, directory, or symlink during restore.
3. **Never mount `docker.sock:ro` expecting read-only safety:** Linux `:ro` bind mounts do not block `POST` calls over Unix domain sockets. Use a filtering socket proxy (`lscr.io/linuxserver/socket-proxy` or `tecnativa/docker-socket-proxy` with `CONTAINERS=1`, `EVENTS=1`, `INFO=1`, and `POST=0`), or switch to `--security-profile=strict` / omit `DOCKER_HOST` if you don't use container discovery. See [Docker Backups](/docs/docker-backups#recommended-docker-compose-setup) for a complete Compose template.
4. **Bind to loopback or terminate TLS behind a reverse proxy:** Publish `"127.0.0.1:9898:9898"` rather than exposing Backrest directly on `0.0.0.0`. See [Reverse Proxy Examples](/cookbooks/reverse-proxy-examples).

## Ransomware Protection: Append-Only Storage

Host hardening protects against privilege escalation and accidental overwrites, but a process that already holds repository credentials can still run `forget`/`prune` unless the **storage backend itself** enforces immutability:

- **Restic REST Server:** Run `rest-server --append-only` so compromised clients can write new snapshots but cannot delete existing snapshots or pack files. Run periodic `forget`/`prune` from a separate administrative schedule or management host.
- **S3 / Backblaze B2 Object Lock:** Enable WORM Object Lock (Governance or Compliance mode) on your backup bucket to prevent remote deletion of existing backup objects within your retention window.
