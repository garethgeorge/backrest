# Security Model & Hardening

Backrest orchestrates `restic` (and optionally `rustic`) on your files and repositories. Because backups often need read access across many directories, security misconfigurations or compromised credentials can carry significant blast radius.

This guide documents Backrest's built-in security profiles, capability gates, flag/environment allowlists, Linux process sandboxing, operator-only path controls, Docker deployment hardening, and backend storage protections.

## Security Architecture

Security policy in Backrest is controlled exclusively by the operator at startup via CLI flags or environment variables — it cannot be weakened or edited from the Web UI or stored in `config.json`.

Key layers of defense:

1. **Authentication & session binding:**
   - Fresh installations default to requiring authentication in initial setup (`disabled: false`) until the operator explicitly chooses otherwise or creates user accounts.
   - Password hashing (`HashPassword`) is rejected unless authentication is disabled, no users are configured yet, or the caller holds a valid session.
   - Session JWTs are pinned to `HS256` and bind a password-hash fingerprint (`pwh` claim), so changing a user's password immediately invalidates all prior tokens for that user.
2. **Download & multihost boundaries:**
   - Download endpoints validate and symlink-resolve target paths so requests and archive entries cannot traverse outside the restore root or staging directory.
   - Multihost peers granted only `PERMISSION_RECEIVE_SHARED_REPOS` have all `hooks` stripped from synced repository definitions on both sender and receiver, preventing an untrusted peer from injecting command or notification hooks.
3. **Security profiles & unified policy enforcement:** Three built-in profiles (`permissive`, `hardened`, `strict`) govern 10 explicit capabilities. Policy checks are enforced consistently across:
   - `ConfigStore` (`WriteGate` wrapping config updates, Web UI saves, and multihost sync mutations)
   - Self-declaring hook handlers (`Handler.RequiredCapability()` enforced fail-closed at hook lookup)
   - `RepoOrchestrator` / `EngineRegistry` right before engine construction, backup, restore, and `RunCommand` execution
   - `${file:...}` secret expansion (`secret.SetFilePathValidator`)
4. **OS no-fork sandbox & path confinement:** On Linux `amd64`/`arm64`, denying `unrestricted_flags` launches `restic`/`rustic` under a `seccomp-bpf` no-fork filter via `--sandbox-exec`. Combined with explicit allowlists/denylists, OS/Backrest exclusions, container mount auto-scoping, and pre-restore `os.Lstat` checks, this blocks arbitrary subprocess execution and out-of-scope file writes.

## Security Profiles

Configure the active profile with `--security-profile` or `BACKREST_SECURITY_PROFILE`:

| Capability | `permissive` (default) | `hardened` (recommended) | `strict` | Controls |
| --- | :---: | :---: | :---: | --- |
| `command_hooks` | Allowed | **Denied** | **Denied** | Execution and Web UI creation of `Hook.ActionCommand` shell hooks |
| `notification_hooks` | Allowed | Allowed | **Denied** | Discord / Gotify / Slack / Shoutrrr / Healthchecks / Telegram hooks |
| `docker_read` | Allowed | Allowed | **Denied** | Docker container discovery, `/events` watch, and container mount resolution |
| `docker_write` | Allowed | **Denied** | **Denied** | `Hook.ActionDocker` container stop / start / pause / unpause lifecycle hooks |
| `run_command` | Allowed | **Denied** | **Denied** | Arbitrary restic CLI subcommands via the `RunCommand` RPC and UI menu |
| `unrestricted_flags` | Allowed | **Denied** | **Denied** | Arbitrary repo/backup CLI flags and external subprocess backends (`sftp:`, `rclone:`); also activates Linux `seccomp-bpf` no-fork sandbox when denied |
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

Example: use `hardened` mode while opting in explicitly to `sftp:` / custom flags, and restrict backup/restore roots:

```bash
backrest \
  --security-profile=hardened \
  --security-allow=unrestricted_flags \
  --allowed-paths=/srv/data,/restore \
  --writable-paths=/restore
```

## Flag & Environment Allowlists and SFTP / Rclone

When `unrestricted_flags` is denied (`hardened` and `strict` profiles):
- Backrest parses `Repo.Flags` and `Plan.BackupFlags` with `shlex` and accepts only a safe allowlist of non-exec tuning/filtering flags (`--no-cache`, `--compression`, `--pack-size`, `--limit-upload`, `--limit-download`, `--one-file-system`, `--exclude-caches`, `--exclude`, `--iexclude`, `--glob`, `--iglob`, `--tag`, `--host`, `-o`/`--option` keys under `s3.`, `b2.`, `azure.`, `gs.`, `swift.`, `rest.`, `local.` excluding `.command`/`.program`/`.exec`/`.script`).
- Flags that read arbitrary files (`--password-file`, `--files-from`, `--exclude-file`, `--cacert`) or execute external commands (`--password-command`, `--key-command`, `-o sftp.args=...`, `-o sftp.command=...`, `-o rclone.program=...`) are rejected.
- **`sftp:` and `rclone:` repositories** require `unrestricted_flags` because restic/rustic must spawn `ssh` or `rclone` subprocesses (which cannot run under the no-fork sandbox and expose OpenSSH option parsing such as `ProxyCommand`). Enable with `--security-allow=unrestricted_flags`.
- **`opendal:fs` / `opendal:local` repositories** (when rustic is enabled) require `OPENDAL_ROOT` to resolve inside `WritablePaths`.

When `unrestricted_env` is denied:
- Only allowlisted backend credential variables (such as `AWS_*` keys/endpoints/region, `B2_ACCOUNT_*`, `AZURE_ACCOUNT_*`, `GOOGLE_PROJECT_ID`, `GOOGLE_ACCESS_TOKEN`, `RESTIC_REST_*`, `OS_*`, safe `OPENDAL_*` except `OPENDAL_ROOT` on non-`fs` backends), `RESTIC_PASSWORD`/`RUSTIC_PASSWORD`, compression/concurrency/Go runtime tuning, proxy variables, and `TZ` are permitted. Dangerous overrides such as `RESTIC_PASSWORD_COMMAND`, `RESTIC_PASSWORD_FILE`, `RESTIC_REPOSITORY`, `LD_PRELOAD`, `PATH`, and `HOME` are rejected.

## Linux `seccomp-bpf` No-Fork Sandbox

On Linux `amd64` and `arm64`, whenever `unrestricted_flags` is denied, Backrest launches every `restic` and `rustic` invocation through its built-in `--sandbox-exec` wrapper before `execve`:

1. Locks the wrapper OS thread (`runtime.LockOSThread()`).
2. Sets `PR_SET_NO_NEW_PRIVS` so privileges can never be regained across `execve`.
3. Installs a permanent `seccomp-bpf` syscall filter (`SECCOMP_MODE_FILTER`) that:
   - Returns `ENOSYS` for `clone3` (forcing Go/libc to use `clone`)
   - Allows OS thread creation (`clone` with `CLONE_THREAD` set) so multi-threaded backup/prune operations run normally
   - Returns `EPERM` (`Operation not permitted`) for `fork`, `vfork`, `ptrace`, and any `clone` call without `CLONE_THREAD`

Even if an allowlist bug or future engine flag attempts to spawn a child process, the Linux kernel refuses process creation.

## Path Controls & Container Auto-Scoping

### Default System & Internal Exclusions
When `system_paths` is denied (`hardened` and `strict` profiles), Backrest rejects:
- The filesystem root (`/`) as a backup or restore path
- `/proc`, `/sys`, `/dev`, `/run/secrets`, `/var/run/secrets`, `/etc/shadow`, `/etc/gshadow` (on Linux/macOS) or `%SystemRoot%\System32\config` (on Windows)
- Backrest's own data, config, SSH (`.backrest-ssh`), and cache (`XDG_CACHE_HOME`) directories — as well as strict ancestor directories that encompass them
- Any symlink (including dangling symlinks) whose canonical target resolves outside the allowed or writable roots

Allowing a broad parent directory (for example `--allowed-paths=/etc`) grants subdirectories like `/etc/nginx` while keeping nested default exclusions such as `/etc/shadow` blocked unless `/etc/shadow` itself is explicitly listed.

During restore, both the API layer (`Restore` RPC) and `RepoOrchestrator.Restore` right before invoking the backup binary verify `CheckWritablePath` and run `os.Lstat(target)` to ensure the destination is writable and does not already exist as a file, directory, or dangling symlink.

### Linux Container Mount Auto-Scoping
When running inside a Linux container (`/.dockerenv`, `/run/.containerenv`, or container cgroup markers) with `unmounted_paths` denied:
- Backrest inspects `/proc/self/mountinfo` at startup to discover mounted volumes, skipping virtual filesystems (`/proc`, `/sys`, `/dev`, `/etc/hosts`, Docker sockets, etc.) and Backrest's own internal state directories.
- If `--allowed-paths` is unset, Backrest automatically scopes backup and UI browse paths to the discovered user mounts.
- If `--writable-paths` is unset, Backrest automatically scopes restores and local repositories strictly to **read-write** user mounts. If all user data mounts are read-only (`:ro`) and no `/restore` volume is mounted writable, restores and new local repositories are denied by default.

## Hardening Docker Deployments

Combine `--security-profile=hardened` with container-level isolation:

1. **Mount backup sources `:ro`:** Mount `/var/lib/docker/volumes` and host bind-mount trees read-only (`:ro`). Even if restic or a hook is compromised, it cannot modify your source data on disk.
2. **Isolate restore destinations:** Provide a single writable mount such as `- ./restore:/restore` (ideally on a host filesystem mounted `nosuid,nodev`). Backrest never overwrites an existing file, directory, or symlink during restore (`os.Lstat` check).
3. **Never mount `docker.sock:ro` expecting read-only safety:** Linux `:ro` bind mounts do not block `POST` calls over Unix domain sockets. Use a filtering socket proxy (`lscr.io/linuxserver/socket-proxy` or `tecnativa/docker-socket-proxy` with `CONTAINERS=1`, `EVENTS=1`, `INFO=1`, and `POST=0`), or switch to `--security-profile=strict` / omit `DOCKER_HOST` if you don't use container discovery. See [Docker Backups](/docs/docker-backups#recommended-docker-compose-setup) for a complete Compose template.
4. **Bind to loopback or terminate TLS behind a reverse proxy:** Publish `"127.0.0.1:9898:9898"` rather than exposing Backrest directly on `0.0.0.0`. See [Reverse Proxy Examples](/cookbooks/reverse-proxy-examples).

## Ransomware Protection: Append-Only Storage

Host hardening protects against privilege escalation and accidental overwrites, but a process that already holds repository credentials can still run `forget`/`prune` unless the **storage backend itself** enforces immutability:

- **Restic REST Server:** Run `rest-server --append-only` so compromised clients can write new snapshots but cannot delete existing snapshots or pack files. Run periodic `forget`/`prune` from a separate administrative schedule or management host.
- **S3 / Backblaze B2 Object Lock:** Enable WORM Object Lock (Governance or Compliance mode) on your backup bucket to prevent remote deletion of existing backup objects within your retention window.
