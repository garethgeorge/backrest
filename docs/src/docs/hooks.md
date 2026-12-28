# Hooks

Hooks in Backrest allow you to respond to various operation lifecycle events, enabling automation and monitoring of your backup operations. This document explains how to configure and use hooks effectively.

## Event Types

Hooks can be triggered by the following events:

### Snapshot Events
- `CONDITION_SNAPSHOT_START`: Triggered when a backup operation begins and will complete before the snapshot starts. The [Error Handling](#error-handling) configuration can be used to stop the backup if the command isn't successful.
- `CONDITION_SNAPSHOT_END`: Triggered when a backup operation completes (regardless of success/failure)
- `CONDITION_SNAPSHOT_SUCCESS`: Triggered when a backup operation completes successfully
- `CONDITION_SNAPSHOT_ERROR`: Triggered when a backup operation fails
- `CONDITION_SNAPSHOT_WARNING`: Triggered when a backup operation encounters non-fatal issues

### Prune Events
- `CONDITION_PRUNE_START`: Triggered when a prune operation begins
- `CONDITION_PRUNE_SUCCESS`: Triggered when a prune operation completes successfully
- `CONDITION_PRUNE_ERROR`: Triggered when a prune operation fails

### Check Events
- `CONDITION_CHECK_START`: Triggered when a check operation begins
- `CONDITION_CHECK_SUCCESS`: Triggered when a check operation completes successfully
- `CONDITION_CHECK_ERROR`: Triggered when a check operation fails

### Forget Events
- `CONDITION_FORGET_START`: Triggered when a forget operation begins
- `CONDITION_FORGET_SUCCESS`: Triggered when a forget operation completes successfully
- `CONDITION_FORGET_ERROR`: Triggered when a forget operation fails

### General Events
- `CONDITION_ANY_ERROR`: Triggered when any operation fails

## Notification Services

Backrest supports multiple notification services for hook delivery:

| Service  | Description                            | Documentation                                                                                       |
| -------- | -------------------------------------- | --------------------------------------------------------------------------------------------------- |
| Discord  | Send notifications to Discord channels | [Discord Webhooks Guide](https://support.discord.com/hc/en-us/articles/228383668-Intro-to-Webhooks) |
| Slack    | Send notifications to Slack channels   | [Slack Webhooks Guide](https://api.slack.com/messaging/webhooks)                                    |
| Gotify   | Send notifications via Gotify server   | [Gotify Documentation](https://github.com/gotify/server)                                            |
| Shoutrrr | Multi-provider notification service    | [Shoutrrr Documentation](https://containrrr.dev/shoutrrr/v0.8/)                                     |
| Healthchecks | Ping Healthchecks.io monitoring URLs | [Healthchecks API](https://healthchecks.io/docs/http_api/)                                          |
| Command  | Execute custom commands                | See [command cookbook](../cookbooks/command-hook-examples)                                       |
| Docker   | Stop/Start or Pause/Unpause Docker containers | See [Docker Backups](./docker-backups#container-lifecycle-hooks)                              |

### Docker Lifecycle Hooks

The `Docker` hook type (`ActionDocker`) stops, starts, pauses, or unpauses Docker containers directly via the Docker Engine HTTP API without requiring a shell or the `docker` CLI binary:

- **Actions**: `ACTION_STOP`, `ACTION_START`, `ACTION_PAUSE`, and `ACTION_UNPAUSE` (with optional `stop_timeout_seconds` for `ACTION_STOP`).
- **Dynamic container targeting**: Leave the hook's target container list empty to automatically target all containers configured in the plan, or specify an explicit list of container names.
- **Stateful restore (`only_restore_affected`)**: Tracks which containers were actually stopped or paused earlier in the same operation flow so already-stopped containers are not unexpectedly started, restores affected containers in reverse order, and rolls back mid-batch stop/pause failures.
- **Self-container protection**: Backrest detects its own container ID and refuses to stop or pause itself.

::: warning Docker Socket Permissions & Security
Docker lifecycle hooks send `POST` requests to the Docker Engine API (and are disabled by default under `BACKREST_SECURITY_PROFILE=hardened` unless `docker_write` is allowed). For discovery-only backups, prefer a filtering Docker socket proxy with `POST=0` instead of exposing `/var/run/docker.sock` directly — note that mounting `/var/run/docker.sock:ro` does **not** restrict API `POST` calls or prevent container-escape escalation.
:::

### Healthchecks.io Integration

The Healthchecks hook type is specifically designed to integrate with [Healthchecks.io](https://healthchecks.io/) or compatible self-hosted instances (such as Watchgoose).

Enter the **plain ping URL** (for example, `https://hc-ping.com/<uuid>`) without appending `/start` or `/fail`. Backrest appends the appropriate endpoint path automatically based on the triggering hook condition, and preserves any query parameters on the URL (such as `?rid=<uuid>` or `?create=1`):

- **Start events (`/start`)**: `CONDITION_SNAPSHOT_START`, `CONDITION_PRUNE_START`, `CONDITION_CHECK_START`, `CONDITION_FORGET_START` — appends `/start` to signal that the operation is running.
- **Success & warning/skipped events (`/` — base ping URL)**: `CONDITION_SNAPSHOT_SUCCESS`, `CONDITION_PRUNE_SUCCESS`, `CONDITION_CHECK_SUCCESS`, `CONDITION_FORGET_SUCCESS`, as well as `CONDITION_SNAPSHOT_WARNING` and `CONDITION_SNAPSHOT_SKIPPED` — pings the configured base URL directly to mark the check **up**.
- **Error events (`/fail`)**: `CONDITION_ANY_ERROR`, `CONDITION_SNAPSHOT_ERROR`, `CONDITION_PRUNE_ERROR`, `CONDITION_CHECK_ERROR`, `CONDITION_FORGET_ERROR` (and `CONDITION_UNKNOWN`) — appends `/fail` to mark the check **down**.
- **Log events (`/log`)**: `CONDITION_SNAPSHOT_END` — appends `/log` to attach an informational log entry without changing the check's up/down status.

::: tip Recommended Conditions
For monitoring backups, configure `CONDITION_SNAPSHOT_START`, `CONDITION_SNAPSHOT_SUCCESS`, and `CONDITION_SNAPSHOT_ERROR` rather than `CONDITION_SNAPSHOT_END` alone. Because `CONDITION_SNAPSHOT_END` maps to `/log`, using it by itself logs the backup summary without ever marking the check as up.
:::

Backrest sends the formatted template summary as the HTTP POST body in plain text, which Healthchecks.io captures as the "ping payload". This is particularly useful for reading error messages or backup statistics directly from the Healthchecks.io dashboard.

## Error Handling

Command hooks support specific error behaviors that determine how Backrest responds to hook failures:

- `ON_ERROR_IGNORE`: Continue execution despite hook failure
- `ON_ERROR_CANCEL`: Stop the operation but don't trigger error handlers
- `ON_ERROR_FATAL`: Stop the operation and trigger error handler hooks

## Template System

Hooks use Go templates for formatting notifications and scripts. The following variables and functions are available:

### Available Variables

| Variable        | Type                         | Description                 | Example Usage                     |
| --------------- | ---------------------------- | --------------------------- | --------------------------------- |
| `Event`         | `v1.Hook_Condition`          | The triggering event        | <code v-pre>{{ .Event }}</code>                    |
| `Task`          | `string`                     | Task name                   | <code v-pre>{{ .Task }}</code>                     |
| `Repo`          | `v1.Repo`                    | Repository information      | <code v-pre>{{ .Repo.Id }}</code>                  |
| `Plan`          | `v1.Plan`                    | Plan information            | <code v-pre>{{ .Plan.Id }}</code>                  |
| `SnapshotId`    | `string`                     | ID of associated snapshot   | <code v-pre>{{ .SnapshotId }}</code>               |
| `SnapshotStats` | `restic.BackupProgressEntry` | Backup operation statistics | See example below                 |
| `CurTime`       | `time.Time`                  | Current timestamp           | <code v-pre>{{ .FormatTime .CurTime }}</code>      |
| `Duration`      | `time.Duration`              | Operation duration          | <code v-pre>{{ .FormatDuration .Duration }}</code> |
| `Error`         | `string`                     | Error message if applicable | <code v-pre>{{ .Error }}</code>                    |

### Helper Functions

| Function           | Description                     | Example                             |
| ------------------ | ------------------------------- | ----------------------------------- |
| `.Summary`         | Generates default event summary | <code v-pre>{{ .Summary }}</code>                    |
| `.FormatTime`      | Formats timestamp               | <code v-pre>{{ .FormatTime .CurTime }}</code>        |
| `.FormatDuration`  | Formats time duration           | <code v-pre>{{ .FormatDuration .Duration }}</code>   |
| `.FormatSizeBytes` | Formats byte sizes              | <code v-pre>{{ .FormatSizeBytes 1048576 }}</code>    |
| `.ShellEscape`     | Escapes strings for shell usage | <code v-pre>{{ .ShellEscape "my string" }}</code>    |
| `.JsonMarshal`     | Converts value to JSON          | <code v-pre>{{ .JsonMarshal .SnapshotStats }}</code> |

> **Command Hook Shell Escaping:** Command hook templates render raw field values by default without automatic shell quoting. Always wrap untrusted runtime fields (such as `.Error`, `.Task`, `.SnapshotId`, or `.Summary`) with <code v-pre>{{ .ShellEscape ... }}</code> when interpolating them into shell commands, and use <code v-pre>{{ .ShellEscape ... }}</code> **unquoted** (e.g., <code v-pre>echo {{ .ShellEscape .Error }}</code> or <code v-pre>echo {{ .ShellEscape .Summary }}</code>) rather than wrapping it in extra single or double quotes. `.ShellEscape` emits POSIX single-quoted tokens on Unix and PowerShell single-quoted tokens when running under `powershell` or `pwsh`.

### Command Hook Shells & Windows PowerShell

::: info Security Profile Requirement
Shell command hooks (`ActionCommand`) execute arbitrary commands on the host and are disabled under `--security-profile=hardened` and `--security-profile=strict` unless explicitly enabled with `--security-allow=command_hooks`.
:::

By default, command hooks run with `sh` on Unix/macOS and `powershell -NoLogo -NoProfile` on Windows. You can select another interpreter by starting the script with a `#!` shebang line (such as `#!/bin/bash`, `#!pwsh`, or `#!powershell`).

When running under PowerShell (`powershell` or `pwsh`), Backrest writes the rendered script (UTF-8 with BOM) to a temporary `.ps1` file and executes it with `-ExecutionPolicy Bypass -File` (unless you pass an explicit non-stdin flag such as `-Command <inline>`, `-File <path>`, or `-EncodedCommand` in the shebang). This allows multi-line `if`/`else` blocks and multi-line strings such as <code v-pre>{{ .ShellEscape .Summary }}</code> to run cleanly without interactive prompt quirks.

## Default Summary Template

Below is the implementation of the `.Summary` function, which you can use as a reference for creating custom templates:

<div v-pre>

```text
Task: "{{ .Task }}" at {{ .FormatTime .CurTime }}
Event: {{ .EventName .Event }}
Repo: {{ .Repo.Id }}
Plan: {{ .Plan.Id }}
Snapshot: {{ .SnapshotId }}
{{ if .Error -}}
Failed to create snapshot: {{ .Error }}
{{ else -}}
{{ if .SnapshotStats -}}

Overview:
- Data added: {{ .FormatSizeBytes .SnapshotStats.DataAdded }}
- Total files processed: {{ .SnapshotStats.TotalFilesProcessed }}
- Total bytes processed: {{ .FormatSizeBytes .SnapshotStats.TotalBytesProcessed }}

Backup Statistics:
- Files new: {{ .SnapshotStats.FilesNew }}
- Files changed: {{ .SnapshotStats.FilesChanged }}
- Files unmodified: {{ .SnapshotStats.FilesUnmodified }}
- Dirs new: {{ .SnapshotStats.DirsNew }}
- Dirs changed: {{ .SnapshotStats.DirsChanged }}
- Dirs unmodified: {{ .SnapshotStats.DirsUnmodified }}
- Data blobs: {{ .SnapshotStats.DataBlobs }}
- Tree blobs: {{ .SnapshotStats.TreeBlobs }}
- Total duration: {{ .SnapshotStats.TotalDuration }}s
{{ end }}
{{ end }}
```
</div>
