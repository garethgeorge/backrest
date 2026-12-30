# Operations Guide

This guide details the core operations available in Backrest and how to configure them effectively. "Operations" in Backrest refer to any task that interacts with your repository, such as creating backups, managing retention, verifying integrity, or restoring files.

## Restic Integration

Backrest executes operations through the [restic](https://restic.net) backup tool. Each operation maps to specific restic commands with additional functionality provided by Backrest.

### Binary Management
- **Location**: Backrest searches for the restic binary in the following order:
  1. Data directory (typically `~/.local/share/backrest`)
  2. `/bin/` directory
  3. The system `$PATH`
- **Version Requirement**: Backrest is only tested against the latest version of restic. It will selectively reject outdated versions.
- **Auto-download**: If no valid binary is found, Backrest downloads a verified version from [GitHub releases](https://github.com/restic/restic/releases).
- **Verification**: Downloads are verified using SHA256 checksums signed by restic maintainers.
- **Override**: Set `BACKREST_RESTIC_COMMAND` environment variable to use a custom restic binary.

### Performance of Remote Repositories
Every restic invocation reopens the repository and loads its index, which is slow on remote repos (SFTP, cloud storage). Two things keep the snapshot browser and the snapshot diff responsive:

- **Persistent restic cache**: restic keeps a local copy of the repository metadata and reuses it between runs. Keep it across restarts: in Docker, mount a persistent volume at `/cache` and set `XDG_CACHE_HOME=/cache` (as in the compose examples); natively, restic uses `~/.cache/restic`. Without it, the first browse or diff after every restart has to download the metadata again.
- **Result caching**: snapshots are immutable, so Backrest keeps recently used directory listings and snapshot diffs in memory and serves repeats without running restic. The first request for a folder or comparison still takes as long as restic needs; the cache is dropped when Backrest restarts or the repo config changes. Its size is configurable per repo with environment variables: `BACKREST_SNAPSHOT_VIEWER_CACHE_LISTINGS` (folder listings, default `512`) and `BACKREST_SNAPSHOT_VIEWER_CACHE_DIFFS` (snapshot diffs, default `32`). Both can also be set with the `--snapshot-viewer-cache-listings` and `--snapshot-viewer-cache-diffs` flags, which take precedence over the environment variables. Set either to `0` to disable that cache.
- **Background preload**: the first time a snapshot is browsed, Backrest loads the folder structure of the whole snapshot in the background with a single restic command, so opening further folders is instant instead of taking one restic run each. Snapshots with more than `BACKREST_SNAPSHOT_VIEWER_PRELOAD_MAX_ENTRIES` files and folders (default `200000`) are not preloaded and keep loading folder by folder; preloading is stopped as soon as the limit is exceeded. The index of up to two snapshots is kept in memory per repo. Set the variable (or the `--snapshot-viewer-preload-max-entries` flag, which takes precedence) to `0` to disable preloading. Preloading is also off when the listing cache is disabled and is currently only done for restic repos.

### Command Execution
- **Environment**: Repository-specific environment variables are injected
- **Flags**: Repository-configured flags are appended to commands
- **Logging**: 
  - Error logs: Last ~500 bytes (split between start/end if longer)
  - Full logs: Available via **[View Logs]** in the UI, truncated to 32KB (split if longer)

::: info
If an operation fails, you can always find the full diagnostic logs in the Backrest UI by clicking on the specific operation block in the history tree. 
:::

## Rustic Integration (Experimental)

Backrest optionally supports [rustic](https://github.com/rustic-rs/rustic) as a per-repository backup engine alongside restic. When enabled on the server, newly created repositories can choose between **Restic** and **Rustic (Experimental)** in the WebUI.

::: warning Experimental Engine
Rustic is currently pre-1.0 upstream (with Windows support and `opendal:sftp` caveats) and should be treated as experimental in Backrest. Test restores regularly. Because rustic shares restic's on-disk repository format, you can cross-verify or restore repositories with `restic` if needed.
:::

### Enabling & Binary Management
- **Opt-In Required**: Rustic support is disabled by default and is not bundled in the Backrest Docker images. Enable it by passing `--enable-rustic` or setting `BACKREST_ENABLE_RUSTIC=true`.
- **Auto-Download & Verification**: When enabled, Backrest searches `BACKREST_RUSTIC_COMMAND`, `$PATH`, and then its data directory (`$BACKREST_DATA/rustic`, i.e. `~/.local/share/backrest/rustic` on Unix or `/data/rustic` in Docker) for the pinned rustic version (`0.12.0`). If absent, it downloads the release archive from [GitHub releases](https://github.com/rustic-rs/rustic/releases) (static `musl` binaries on Linux `amd64`/`arm64`, compatible with both Alpine and Scratch images) and verifies both its SHA256 checksum and Ed25519 minisign signature before installing into the data directory.
- **Container Mounts & Persistence**: In Docker, mounting a persistent, executable volume at `/data` (`BACKREST_DATA=/data`) preserves the auto-downloaded `rustic` binary across container restarts. If your container has no outbound access to GitHub or `/data` is mounted `noexec`, bind-mount a `rustic` binary into `$PATH` (e.g. `/usr/local/bin/rustic`) or at a custom path and set `BACKREST_RUSTIC_COMMAND` (or `--rustic-cmd`).
- **Override**: Set `BACKREST_RUSTIC_COMMAND` (or pass `--rustic-cmd`) to point to a custom rustic binary. Setting this override implicitly enables rustic unless `--enable-rustic=false` or `BACKREST_ENABLE_RUSTIC=false` is explicitly set.

### Rustic-Native URIs & Credentials
- **Native URIs**: Rustic repositories must use rustic-native repository URIs (e.g. a bare local path, `local:/path/to/repo`, `rclone:remote:path`, `rest:https://...`, or `opendal:<service>` such as `opendal:s3` or `opendal:sftp`). Restic backend schemes such as `s3:`, `b2:`, or `sftp:` are not translated automatically.
- **Native Environment Variables**: Provide credentials and backend options using rustic environment variables (`RUSTIC_PASSWORD`, `RUSTIC_PASSWORD_FILE`, `RUSTIC_PASSWORD_COMMAND`, `RUSTIC_KEY*`, `RUSTIC_USE_PROFILE`, `OPENDAL_*`, `RUSTIC_REPO_OPT_*`). `RESTIC_PASSWORD*` and `--insecure-no-password` are not accepted for rustic repositories.
- **Profile Isolation**: Backrest passes an empty profile (`--use-profile`) so ambient `rustic.toml` files on the host do not unexpectedly affect managed backups unless you explicitly pass `-P`, `--use-profile`, or set `RUSTIC_USE_PROFILE`.

### Behavioral Differences vs. Restic
- **Two-Phase Lock-Free Prune**: Backrest uses rustic's default two-phase prune (`--keep-marked 23h`). Unused packs are marked on the first prune and reclaimed by a subsequent prune after 23 hours, so disk space is not freed immediately on the first run.
- **No Repository Locking**: Rustic uses lock-free append-only repository operations, so **Unlock** / **Auto-Unlock** controls are hidden in the WebUI and unnecessary. Avoid running `restic prune` concurrently while rustic is actively writing to the same repository.
- **Progress Counts & Engine Immutability**: Rustic's JSON progress stream omits live per-file counts during backups (`—` is displayed until the completion summary). A repository's engine cannot be switched in-place after creation.

## Scheduling System

Backrest provides flexible scheduling options for all operations through policies and clocks.

### Schedule Policies

| Policy         | Description                     | Use Case                                                  |
| -------------- | ------------------------------- | --------------------------------------------------------- |
| Disabled       | Operation will not run          | Temporarily disable operations                            |
| Cron           | Standard cron expression timing | Precise scheduling (e.g., `0 0 * * *` for daily midnight) |
| Interval Days  | Run every N days                | Regular daily+ intervals                                  |
| Interval Hours | Run every N hours               | Regular sub-daily intervals                               |

### Cron Expression Syntax

Cron schedules accept the standard five fields (minute, hour, day of month, month, day of week) with the usual `*`, `,`, `-`, and `/` operators. Day of week accepts `0`-`7` (both `0` and `7` mean Sunday) or the names `SUN`-`SAT`.

The following extensions are also supported:

| Syntax      | Meaning                                    | Example                                           |
| ----------- | ------------------------------------------ | ------------------------------------------------- |
| `#`         | Nth weekday of the month                   | `0 0 * * 1#1` runs on the first Monday             |
| `L`         | Last day of the month                      | `0 0 L * *` runs on the last day of each month     |
| `<dow>L`    | Last given weekday of the month            | `0 0 * * 5L` runs on the last Friday               |
| `<dom>W`    | Nearest weekday to a day of the month      | `0 0 15W * *` runs on the weekday nearest the 15th |
| `?`         | Same as `*`                                | `0 0 * * ?`                                        |
| `@` aliases | `@yearly`, `@monthly`, `@weekly`, `@daily`, `@hourly` | `@daily` runs at midnight              |

Longer expressions are also accepted. Six fields adds a trailing year (`minute hour day-of-month month day-of-week year`), and seven fields adds both a leading seconds field and a trailing year (`second minute hour day-of-month month day-of-week year`).

Expressions that are syntactically valid but can never match a real date, such as `0 0 30 2 *`, are rejected when the configuration is saved rather than silently never running.

### Schedule Clocks

| Clock         | Description                    | Best For                                |
| ------------- | ------------------------------ | --------------------------------------- |
| Local         | Local timezone wall-clock      | Frequent operations (hourly+)           |
| UTC           | UTC timezone wall-clock        | Cross-timezone coordination             |
| Last Run Time | Relative to previous execution | Infrequent operations, preventing skips |

::: info
**Scheduling Best Practices**
- **Backup Operations** (Plan Settings):
  - Hourly or more frequent: Use "Local" clock
  - Daily or less frequent: Use "Last Run Time" clock
- **Prune/Check Operations** (Repo Settings):
  - Run infrequently (e.g., monthly)
  - Use "Last Run Time" clock to prevent skips
:::

## Operation Types

### 💾 Backup
[Restic Documentation](https://restic.readthedocs.io/en/latest/040_backup.html)

Creates snapshots of your data using `restic backup`.

**Process Flow:**
1. **Start**
   - Triggers `CONDITION_SNAPSHOT_START` hooks
   - Applies hook failure policies if needed
2. **Execution**
   - Runs `restic backup`
   - Tags snapshot with `plan:{PLAN_ID}` and `created-by:{INSTANCE_ID}`
3. **Completion**
   - Records operation metadata (files, bytes, snapshot ID)
   - Triggers appropriate hooks:
     - Error: `CONDITION_SNAPSHOT_ERROR`
     - Success: `CONDITION_SNAPSHOT_SUCCESS`
     - In both cases: `CONDITION_SNAPSHOT_END`
4. **Post-processing**
   - Runs forget operation if retention policy exists

**Snapshot Tags:**
- `plan:{PLAN_ID}`: Groups snapshots by backup plan
- `created-by:{INSTANCE_ID}`: Identifies creating Backrest instance

### 🕰️ Forget
[Restic Documentation](https://restic.readthedocs.io/en/latest/060_forget.html)

Manages snapshot retention using `restic forget --tag plan:{PLAN_ID}`.

**Retention Policies:**
- **By Count**: `--keep-last {COUNT}`
- **By Time Period**: `--keep-{hourly,daily,weekly,monthly,yearly} {COUNT}`

### ✂️ Prune
[Restic Documentation](https://restic.readthedocs.io/en/latest/060_forget.html#removing-unreferenced-data)

Removes unreferenced data using `restic prune`. Like Backup, Prune operations trigger their respective lifecycle hooks (e.g., `CONDITION_PRUNE_START`).

**Configuration:**
- Scheduled in repo settings
- Appears under `_system_` plan
- **Parameters:**
  - Schedule timing
  - Max unused percent (controls repacking threshold)

::: info
**Optimization Tips:**
- Run infrequently (monthly recommended)
- Use higher max unused percent (5-10%) to reduce repacking
- Consider storage costs vs. cleanup frequency
:::

### 🔍 Check
[Restic Documentation](https://restic.readthedocs.io/en/latest/045_working_with_repos.html#checking-integrity-and-consistency)

Verifies repository integrity using `restic check`.

**Configuration:**
- Scheduled in repo settings
- Appears under `_system_` plan
- **Parameters:**
  - Schedule timing
  - Read data percentage

::: warning
A value of 100% for *read data%* will read/download every pack file in your repository. This can be very slow and, if your provider bills for egress bandwidth, can be expensive. It is recommended to set this to 0% or a low value (e.g. 10%) for most use cases.
:::