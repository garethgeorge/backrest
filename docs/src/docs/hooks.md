# Hooks

Hooks in Backrest allow you to respond to various operation lifecycle events, enabling automation and monitoring of your backup operations. This document explains how to configure and use hooks effectively.

## Triggers: Scopes & Edges

Hooks are triggered by `triggers` entries, each pairing a **Scope** with one or more **Edges** (multiple `triggers` entries can be combined on a single hook).

### Scopes
- `SCOPE_FLOW`: Wraps an entire flow from creation through follow-up operations (for example, a backup flow runs `SCOPE_FLOW` enter → `SCOPE_TASK_BACKUP` → `IndexSnapshots` → follow-up `OneoffForget` → `SCOPE_FLOW` exit).
- `SCOPE_TASK`: Wildcard matching any task scope (used for alerts such as "any task failed").
- `SCOPE_TASK_BACKUP`: Backup tasks.
- `SCOPE_TASK_FORGET`: Forget tasks.
- `SCOPE_TASK_PRUNE`: Prune tasks.
- `SCOPE_TASK_CHECK`: Check tasks.
- `SCOPE_TASK_RESTORE`: Restore tasks.

### Edges
- `EDGE_ENTER`: Fired when entering a scope, before the work inside it begins. The [Error Handling](#error-handling) policy controls whether a failed enter hook cancels, retries, fails, or is ignored.
- `EDGE_EXIT`: Fired when leaving a scope regardless of outcome (always runs after a matching `EDGE_ENTER` succeeds for paired lifecycle hooks, in reverse/LIFO order).
- `EDGE_EXIT_SUCCESS`: Fired when leaving a scope with a successful outcome.
- `EDGE_EXIT_WARNING`: Fired when leaving a scope with non-fatal warnings.
- `EDGE_EXIT_SKIPPED`: Fired when leaving a scope that was skipped (for example, an unchanged backup with `--skip-if-unchanged`).
- `EDGE_EXIT_ERROR`: Fired when leaving a scope with an error outcome.

::: info Skipped Backup Edge (`--skip-if-unchanged`)
Outcome edges are mutually exclusive: an unchanged backup emits `EDGE_EXIT_SKIPPED` (and `EDGE_EXIT`), **not** `EDGE_EXIT_SUCCESS`. If an existing v7 Healthchecks hook explicitly listed `CONDITION_SNAPSHOT_SUCCESS` without `CONDITION_SNAPSHOT_SKIPPED`, add `EDGE_EXIT_SKIPPED` (or switch to default bracketed mode by omitting `edges`) so skipped backups continue to ping the check as up.
:::

### Trigger Modes & Legacy `conditions`

Each hook type advertises its allowed scopes, edges, and trigger mode via `BackrestUI.GetCapabilities`:
- **Edges (`TRIGGER_MODE_EDGES`)**: Notification hooks require explicit `edges` on every trigger.
- **Bracket (`TRIGGER_MODE_BRACKET`)**: Paired lifecycle hooks (`actionDockerLifecycle`, `actionBackgroundCommand`) omit `edges` and run automatically on `EDGE_ENTER` and `EDGE_EXIT` for a single concrete scope (`SCOPE_FLOW` or one `SCOPE_TASK_*` scope; `SCOPE_FLOW` and task scopes cannot be combined on the same bracketed hook).
- **Flexible (`TRIGGER_MODE_FLEXIBLE`)**:
  - `actionCommand` runs either on explicit `edges` (`command` only) or in bracketed paired enter/exit mode (omitting `edges` on a concrete scope, running `command` on `EDGE_ENTER` and `exit_command` on `EDGE_EXIT` in LIFO order if enter succeeded).
  - `actionHealthchecks` accepts either explicit `edges` or omitted `edges` on a concrete scope (which expands to all lifecycle edges automatically).
  - For both, `SCOPE_TASK` still requires explicit edges, and bracketed and explicit triggers cannot be mixed on the same hook.

The deprecated `conditions` field (`CONDITION_SNAPSHOT_*`, `CONDITION_PRUNE_*`, `CONDITION_CHECK_*`, `CONDITION_FORGET_*`, `CONDITION_ANY_ERROR`) remains readable for declarative external configs and legacy clients, but cannot be set alongside `triggers` on the same hook (and cannot be used with `actionDockerLifecycle`, `actionBackgroundCommand`, or `actionCommand.exit_command`).

### Config Migration (v8) & Multihost Sync

On startup, config migration v8 updates mutable `config.json` files:
- Converts legacy `conditions` to equivalent `triggers` across all hooks.
- Collapses adjacent legacy `DockerPlanControls` preset pairs (`ACTION_STOP`+`ACTION_START` and `ACTION_PAUSE`+`ACTION_UNPAUSE` targeting plan containers with `onlyRestoreAffected: true`, `CONDITION_SNAPSHOT_START` followed by `CONDITION_SNAPSHOT_END` with `ON_ERROR_IGNORE`) into a single `actionDockerLifecycle` hook on `SCOPE_TASK_BACKUP`.

Declarative `--external-config` files are not migrated in place, so legacy `conditions` remain supported indefinitely there.

::: warning Multihost Sync Upgrade Order
Older Backrest peers unmarshaling config updates with `protojson` silently ignore unknown fields (`triggers`, `actionDockerLifecycle`, `actionBackgroundCommand`). Upgrade sync clients before pushing v8 configs from a newer server.
:::

## Notification Services

Backrest supports multiple notification services for hook delivery:

| Service  | Description                            | Documentation                                                                                       |
| -------- | -------------------------------------- | --------------------------------------------------------------------------------------------------- |
| Discord  | Send notifications to Discord channels | [Discord Webhooks Guide](https://support.discord.com/hc/en-us/articles/228383668-Intro-to-Webhooks) |
| Slack    | Send notifications to Slack channels   | [Slack Webhooks Guide](https://api.slack.com/messaging/webhooks)                                    |
| Gotify   | Send notifications via Gotify server   | [Gotify Documentation](https://github.com/gotify/server)                                            |
| Shoutrrr | Multi-provider notification service, including [email](#email-notifications-smtp) | [Shoutrrr Documentation](https://shoutrrr.nickfedor.com/latest/services/overview/) |
| Healthchecks | Ping Healthchecks.io monitoring URLs | [Healthchecks API](https://healthchecks.io/docs/http_api/)                                          |
| Command  | Execute custom commands (explicit edges or paired enter/exit) | See [command cookbook](../cookbooks/command-hook-examples) |
| Background Command | Long-lived process across a scope using `$BACKREST_READY_FD` (Unix only) | See [Background Command Hooks](#background-command-hooks) |
| Docker Lifecycle | Paired Stop/Restart, Pause/Unpause, or Start/Stop for Docker containers | See [Docker Backups](./docker-backups#container-lifecycle-hooks) |

### Background Command Hooks

The `Background Command` hook type (`actionBackgroundCommand`) runs a single long-lived script across a concrete scope (`SCOPE_FLOW` or a `SCOPE_TASK_*` scope, omitting `edges`) on Unix platforms (Linux, macOS, FreeBSD). It is hidden from `BackrestUI.GetCapabilities` and rejected at runtime on Windows because readiness signaling uses inherited Unix pipe file descriptors.

- **Readiness via `BACKREST_READY_FD`**: Backrest creates an OS pipe, passes the write end as FD 3 to the child process, and sets `BACKREST_READY_FD=3`. Once your setup is ready (for example after mounting a disk or waiting for a local server port), write any byte to it (e.g. `echo >&"$BACKREST_READY_FD"`). Backrest blocks `EDGE_ENTER` up to `ready_timeout_seconds` (default 30s), fails immediately if the process exits or closes the FD before writing, and drains any extra bytes so multi-byte writes never trigger `SIGPIPE` or block on inherited grandchild FDs.
- **Process-group shutdown**: On `EDGE_EXIT` (in LIFO order relative to other bracketed hooks), Backrest sends `SIGTERM` to the entire process group (`-pid`), waits up to `stop_timeout_seconds` (default 10s), and escalates to `SIGKILL` if the group does not exit in time. Exit code `0` or signal termination from `SIGTERM`/`SIGINT` (`143`/`130`) is treated as a clean stop; crashing unexpectedly before `EDGE_EXIT` reports an error.
- **Live operation log**: Backrest keeps a single `OperationRunHook` in `STATUS_INPROGRESS` for the duration of the scope so stdout/stderr streams live into the Operation Tree until shutdown completes.

### Docker Lifecycle Hooks

The `Docker Lifecycle` hook type (`actionDockerLifecycle`) manages Docker containers directly via the Docker Engine HTTP API without requiring a shell or the `docker` CLI binary:

- **Modes**: `MODE_STOP_AND_RESTART`, `MODE_PAUSE_AND_UNPAUSE`, and `MODE_START_AND_STOP` (with optional `stop_timeout_seconds` for stop actions).
- **Scopes**: Supported on `SCOPE_TASK_BACKUP`, `SCOPE_FLOW` (keeps containers stopped/paused across follow-up operations such as `IndexSnapshots` and `OneoffForget`), and `SCOPE_TASK_RESTORE`.
- **Dynamic container targeting**: Leave the hook's target container list empty to automatically target all containers configured in the plan, or specify an explicit list of container names.
- **Stateful restore (`only_restore_affected`)**: Tracks in memory which containers were actually stopped, paused, or started on `EDGE_ENTER` so unaffected containers are left alone on `EDGE_EXIT`, restores affected containers in reverse order, and rolls back mid-batch failures.
- **Self-container protection**: Backrest detects its own container ID and refuses to stop or pause itself (including on `MODE_START_AND_STOP` exit).

The legacy unpaired `actionDocker` hook (`ACTION_STOP`, `ACTION_START`, `ACTION_PAUSE`, `ACTION_UNPAUSE`) remains supported for backward compatibility using ephemeral per-flow state, but is hidden from the "Add Hook" menu for new hooks.

::: warning Docker Socket Permissions
Docker lifecycle hooks require read-write access to the Docker socket (mount `/var/run/docker.sock:/var/run/docker.sock` without `:ro`). Read-only discovery and backups work with `:ro`.
:::

### Healthchecks.io Integration

The Healthchecks hook type is specifically designed to integrate with [Healthchecks.io](https://healthchecks.io/) or compatible self-hosted instances (such as Watchgoose).

Enter the **plain ping URL** (for example, `https://hc-ping.com/<uuid>`) without appending `/start` or `/fail`. Backrest appends the appropriate endpoint path automatically based on the triggering edge, and preserves any query parameters on the URL (such as `?rid=<uuid>` or `?create=1`):

- **Enter edge (`/start`)**: `EDGE_ENTER` — appends `/start` to signal that the scope is running.
- **Success, warning & skipped edges (`/` — base ping URL)**: `EDGE_EXIT_SUCCESS`, `EDGE_EXIT_WARNING`, and `EDGE_EXIT_SKIPPED` — pings the configured base URL directly to mark the check **up**.
- **Error edge (`/fail`)**: `EDGE_EXIT_ERROR` (and any unknown edge) — appends `/fail` to mark the check **down**.
- **Exit edge (`/log`)**: `EDGE_EXIT` — appends `/log` to attach an informational log entry without changing the check's up/down status.

Because Healthchecks uses `TRIGGER_MODE_FLEXIBLE`, omitting `edges` on a concrete scope (such as `SCOPE_FLOW` or `SCOPE_TASK_BACKUP`) subscribes to all edges automatically. If you configure explicit edges instead:

::: tip Recommended Edges
For monitoring backups, include `EDGE_ENTER`, `EDGE_EXIT_SUCCESS`, `EDGE_EXIT_SKIPPED` (if using `--skip-if-unchanged`), and `EDGE_EXIT_ERROR` rather than `EDGE_EXIT` alone. Because `EDGE_EXIT` maps to `/log`, using it by itself logs the backup summary without ever marking the check as up.
:::

Backrest sends the formatted template summary as the HTTP POST body in plain text, which Healthchecks.io captures as the "ping payload". This is particularly useful for reading error messages or backup statistics directly from the Healthchecks.io dashboard.

### Email Notifications (SMTP)

Backrest has no dedicated email hook: email is sent by the Shoutrrr hook through its [SMTP service](https://shoutrrr.nickfedor.com/latest/services/email/smtp/). Add a Shoutrrr hook, pick the scope and edges to be alerted on (for example `SCOPE_TASK_BACKUP` with `EDGE_EXIT_ERROR`, or `SCOPE_TASK` with `EDGE_EXIT_ERROR`), and use a URL of this form:

```text
smtp://USERNAME:PASSWORD@mail.example.com:587/?from=backrest@example.com&to=admin@example.com&subject=Backrest%20alert&requirestarttls=yes
```

- **Port 587** is upgraded to TLS with STARTTLS. Keep `requirestarttls=yes`, so that the hook fails if the server does not offer STARTTLS instead of carrying on over an unencrypted connection. For **port 465** (implicit TLS), add `encryption=ImplicitTLS`.
- **Percent-encode the username and the password.** A password that contains `/`, `?`, `#`, `%` or a space cannot be written as is: the URL is not parsed and the hook fails. Encode these characters (`/` becomes `%2F`, for example). A login such as `alerts@example.com` can be written `alerts%40example.com`.
- `from` is the sender and `to` the recipient; several recipients are separated by commas and each receives its own mail. `subject` is the subject of the mail. The body is the hook template, or the [default summary](#default-summary-template) when the template is left empty.
- The server certificate is verified. A server with a self-signed certificate is refused unless `skiptlsverify=yes` is added; use it only for testing.

The URL contains the SMTP password. Instead of storing it in the configuration, write the whole URL to a file that only the Backrest user can read, and reference that file in the hook (see [Secret Indirection](../cookbooks/declarative-config#secret-indirection-password-hashes)):

```text
${file:/etc/backrest/smtp-url}
```

If the mail cannot be sent, the hook operation is shown as failed in the operation list, with the error as its message.

## Error Handling

Command, Background Command, and Docker Lifecycle hooks support specific error behaviors that determine how Backrest responds to hook failures:

- `ON_ERROR_IGNORE`: Continue execution despite hook failure
- `ON_ERROR_CANCEL`: Stop the operation without triggering error handlers
- `ON_ERROR_FATAL`: Stop the operation and trigger error handler hooks

## Template System

Hooks use Go templates for formatting notifications and scripts. The following variables and functions are available:

### Available Variables

| Variable        | Type                         | Description                 | Example Usage                     |
| --------------- | ---------------------------- | --------------------------- | --------------------------------- |
| `Scope`         | `v1.Hook_Scope`              | The triggering scope        | <code v-pre>{{ .ScopeName .Scope }}</code>           |
| `Edge`          | `v1.Hook_Edge`               | The triggering edge         | <code v-pre>{{ .EdgeName .Edge }}</code>             |
| `Event`         | `v1.Hook_Condition`          | Legacy condition equivalent, if any | <code v-pre>{{ .EventName .Event }}</code>   |
| `Task`          | `string`                     | Task name                   | <code v-pre>{{ .Task }}</code>                     |
| `Repo`          | `v1.Repo`                    | Repository information      | <code v-pre>{{ .Repo.Id }}</code>                  |
| `Plan`          | `v1.Plan`                    | Plan information            | <code v-pre>{{ .Plan.Id }}</code>                  |
| `SnapshotId`    | `string`                     | ID of associated snapshot (task scopes) | <code v-pre>{{ .SnapshotId }}</code>     |
| `SnapshotStats` | `restic.BackupProgressEntry` | Backup operation statistics (backup task scope) | See example below                 |
| `CurTime`       | `time.Time`                  | Current timestamp           | <code v-pre>{{ .FormatTime .CurTime }}</code>      |
| `Duration`      | `time.Duration`              | Operation duration          | <code v-pre>{{ .FormatDuration .Duration }}</code> |
| `Error`         | `string`                     | Error message if applicable | <code v-pre>{{ .Error }}</code>                    |

### Helper Functions

| Function           | Description                     | Example                             |
| ------------------ | ------------------------------- | ----------------------------------- |
| `.Summary`         | Generates default event summary | <code v-pre>{{ .Summary }}</code>                    |
| `.EventLabel`      | Human-readable label for the current scope/edge (uses legacy `.EventName .Event` when mapped) | <code v-pre>{{ .EventLabel }}</code> |
| `.ScopeName`       | Short name for a `v1.Hook_Scope` (`flow`, `task`, `backup`, `forget`, `prune`, `check`, `restore`) | <code v-pre>{{ .ScopeName .Scope }}</code> |
| `.EdgeName`        | Short name for a `v1.Hook_Edge` (`enter`, `exit`, `success`, `warning`, `error`, `skipped`) | <code v-pre>{{ .EdgeName .Edge }}</code> |
| `.IsErrorEdge`     | Returns `true` when the edge is `EDGE_EXIT_ERROR` | <code v-pre>{{ .IsErrorEdge .Edge }}</code> |
| `.FormatTime`      | Formats timestamp               | <code v-pre>{{ .FormatTime .CurTime }}</code>        |
| `.FormatDuration`  | Formats a `time.Duration` or a number of seconds as a compact human-readable string (e.g. `1.235s`, `3m30s`, `1h23m45s`). Rounded to the nearest millisecond below 10s and to the nearest second from 10s up. | <code v-pre>{{ .FormatDuration .SnapshotStats.TotalDuration }}</code> |
| `.FormatSizeBytes` | Formats byte sizes              | <code v-pre>{{ .FormatSizeBytes 1048576 }}</code>    |
| `.ShellEscape`     | Escapes strings for shell usage | <code v-pre>{{ .ShellEscape "my string" }}</code>    |
| `.JsonMarshal`     | Converts value to JSON          | <code v-pre>{{ .JsonMarshal .SnapshotStats }}</code> |

> **Command Hook Shell Escaping:** Command hook templates render raw field values by default without automatic shell quoting. Always wrap untrusted runtime fields (such as `.Error`, `.Task`, `.SnapshotId`, or `.Summary`) with <code v-pre>{{ .ShellEscape ... }}</code> when interpolating them into shell commands, and use <code v-pre>{{ .ShellEscape ... }}</code> **unquoted** (e.g., <code v-pre>echo {{ .ShellEscape .Error }}</code> or <code v-pre>echo {{ .ShellEscape .Summary }}</code>) rather than wrapping it in extra single or double quotes. `.ShellEscape` emits POSIX single-quoted tokens on Unix and PowerShell single-quoted tokens when running under `powershell` or `pwsh`.

### Command Hook Shells & Windows PowerShell

By default, command hooks run with `sh` on Unix/macOS and `powershell -NoLogo -NoProfile` on Windows. You can select another interpreter by starting the script with a `#!` shebang line (such as `#!/bin/bash`, `#!pwsh`, or `#!powershell`).

When running under PowerShell (`powershell` or `pwsh`), Backrest writes the rendered script (UTF-8 with BOM) to a temporary `.ps1` file and executes it with `-ExecutionPolicy Bypass -File` (unless you pass an explicit non-stdin flag such as `-Command <inline>`, `-File <path>`, or `-EncodedCommand` in the shebang). This allows multi-line `if`/`else` blocks and multi-line strings such as <code v-pre>{{ .ShellEscape .Summary }}</code> to run cleanly without interactive prompt quirks.

## Default Summary Template

Below is the implementation of the `.Summary` function for backup task exit notifications, which you can use as a reference for creating custom templates:

<div v-pre>

```text
Backrest Snapshot Notification
Task: {{ .Task }} at {{ .FormatTime .CurTime }}
Event: {{ .EventLabel }}
Snapshot: {{ .SnapshotId }}
{{ if .Error -}}
Error: {{ .Error }}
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
- Total duration: {{ .FormatDuration .SnapshotStats.TotalDuration }}
{{ end }}
{{ end }}
```
</div>
