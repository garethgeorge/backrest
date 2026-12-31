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

On exit, Backrest fires `EDGE_EXIT` together with exactly one mutually exclusive outcome edge (`EDGE_EXIT_SUCCESS`, `EDGE_EXIT_WARNING`, `EDGE_EXIT_SKIPPED`, or `EDGE_EXIT_ERROR`).

### Trigger Modes

Hook types support one of three trigger styles:
- **Explicit edges:** Notification hooks (Discord, Slack, Gotify, Shoutrrr, Telegram) require one or more explicit `edges` on every trigger.
- **Bracketed lifecycle:** Lifecycle hooks (`actionDockerLifecycle`, `actionBackgroundCommand`, `actionHealthchecks`) omit `edges` and bind to a single concrete scope (`SCOPE_FLOW` or one `SCOPE_TASK_*` scope).
- **Flexible (`actionCommand`):** Command hooks can either run a single `command` on explicit `edges`, or run in paired enter/exit mode (omitting `edges` on a concrete scope to run `command` on `EDGE_ENTER` and `exit_command` on `EDGE_EXIT` in reverse/LIFO order when enter succeeds). Wildcard `SCOPE_TASK` requires explicit edges.

## Notification Services

Backrest supports multiple notification services for hook delivery:

| Service  | Description                            | Documentation                                                                                       |
| -------- | -------------------------------------- | --------------------------------------------------------------------------------------------------- |
| Discord  | Send notifications to Discord channels | [Discord Webhooks Guide](https://support.discord.com/hc/en-us/articles/228383668-Intro-to-Webhooks) |
| Slack    | Send notifications to Slack channels   | [Slack Webhooks Guide](https://api.slack.com/messaging/webhooks)                                    |
| Gotify   | Send notifications via Gotify server   | [Gotify Documentation](https://github.com/gotify/server)                                            |
| Telegram | Send notifications via Telegram Bot API | [Telegram Bot API](https://core.telegram.org/bots/api)                                              |
| Shoutrrr | Multi-provider notification service, including [email](#email-notifications-smtp) | [Shoutrrr Documentation](https://shoutrrr.nickfedor.com/latest/services/overview/) |
| Healthchecks | Ping Healthchecks.io monitoring URLs | [Healthchecks API](https://healthchecks.io/docs/http_api/)                                          |
| Command  | Execute custom commands (explicit edges or paired enter/exit) | See [command cookbook](../cookbooks/command-hook-examples) |
| Background Command | Long-lived process across a scope using `$BACKREST_READY_FD` (Unix only) | See [Background Command Hooks](#background-command-hooks) |
| Docker Lifecycle | Paired Stop/Restart, Pause/Unpause, or Start/Stop for Docker containers | See [Docker Backups](./docker-backups#container-lifecycle-hooks) |

### Background Command Hooks

The `Background Command` hook type (`actionBackgroundCommand`) runs a long-lived process across a concrete scope (`SCOPE_FLOW` or a `SCOPE_TASK_*` scope, omitting `edges`). It is supported on Unix platforms (Linux, macOS, FreeBSD) only.

- **Readiness via `$BACKREST_READY_FD`**: Backrest creates a pipe, passes its write end to the child process, and sets `BACKREST_READY_FD` to that file descriptor number. Once your setup is ready, write any byte to it (for example `echo ready >&"$BACKREST_READY_FD"`). Backrest waits up to `ready_timeout_seconds` (default 30s) before starting the scope, and fails if the process exits or closes the FD before signaling readiness.
- **Process-group shutdown**: On `EDGE_EXIT`, Backrest sends `SIGTERM` to the hook's process group, waits up to `stop_timeout_seconds` (default 10s), and escalates to `SIGKILL` if it does not exit in time. Exit code `0` or termination by `SIGTERM`/`SIGINT` (`143`/`130`) counts as a clean stop; crashing before `EDGE_EXIT` reports an error.
- **Live operation log**: stdout and stderr stream live into the hook's operation entry until shutdown completes.

Minimal example:

```bash
#!/bin/sh
trap 'echo "cleaning up"; exit 0' TERM INT

# Run setup (e.g. start a tunnel or mount a volume), then signal readiness:
echo ready >&"$BACKREST_READY_FD"

# Stay alive until Backrest sends SIGTERM on scope exit:
while :; do sleep 60 & wait $!; done
```

See the [command cookbook](../cookbooks/command-hook-examples) for fuller examples such as running an `rclone serve` proxy or mounting a disk.

### Docker Lifecycle Hooks

The `Docker Lifecycle` hook type (`actionDockerLifecycle`) manages Docker containers directly via the Docker Engine HTTP API (`MODE_STOP_AND_RESTART`, `MODE_PAUSE_AND_UNPAUSE`, or `MODE_START_AND_STOP`) on `SCOPE_TASK_BACKUP`, `SCOPE_FLOW`, or `SCOPE_TASK_RESTORE`, with stateful reverse-order restore and self-container protection.

See [Docker Backups — Container Lifecycle Hooks](./docker-backups#container-lifecycle-hooks) for full configuration details and Docker socket permission requirements.

### Healthchecks.io Integration

The Healthchecks hook type is specifically designed to integrate with [Healthchecks.io](https://healthchecks.io/) or compatible self-hosted instances (such as Watchgoose).

Enter the **plain ping URL** (for example, `https://hc-ping.com/<uuid>`) without appending `/start` or `/fail`. Backrest appends the appropriate endpoint path automatically based on the triggering edge, and preserves any query parameters on the URL (such as `?rid=<uuid>` or `?create=1`):

- **Enter edge (`/start`)**: `EDGE_ENTER` — appends `/start` to signal that the scope is running.
- **Success, warning & skipped edges (`/` — base ping URL)**: `EDGE_EXIT_SUCCESS`, `EDGE_EXIT_WARNING`, and `EDGE_EXIT_SKIPPED` — pings the configured base URL directly to mark the check **up**.
- **Error edge (`/fail`)**: `EDGE_EXIT_ERROR` — appends `/fail` to mark the check **down**.
- **Exit edge (`/log`)**: `EDGE_EXIT` — appends `/log` to attach an informational log entry without changing the check's up/down status.

Healthchecks hooks always run in bracketed mode on a single concrete scope (such as `SCOPE_FLOW` or `SCOPE_TASK_BACKUP`), omitting `edges` so all lifecycle edges above are handled automatically. Warnings (`EDGE_EXIT_WARNING`) and skipped backups (`EDGE_EXIT_SKIPPED`) ping the base URL as up with the details in the POST body; only errors (`EDGE_EXIT_ERROR`) ping `/fail`.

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
| `Event`         | `v1.Hook_Condition`          | Condition equivalent, if any | <code v-pre>{{ .EventName .Event }}</code>   |
| `Task`          | `string`                     | Task name                   | <code v-pre>{{ .Task }}</code>                     |
| `Instance`      | `tasks.InstanceVars`         | Instance information        | <code v-pre>{{ .Instance.Id }}</code>              |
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
| `.EventLabel`      | Human-readable label for the current scope and edge | <code v-pre>{{ .EventLabel }}</code> |
| `.ScopeName`       | Short name for a `v1.Hook_Scope` (`flow`, `task`, `backup`, `forget`, `prune`, `check`, `restore`) | <code v-pre>{{ .ScopeName .Scope }}</code> |
| `.EdgeName`        | Short name for a `v1.Hook_Edge` (`enter`, `exit`, `success`, `warning`, `error`, `skipped`) | <code v-pre>{{ .EdgeName .Edge }}</code> |
| `.IsEnterEdge`     | Returns `true` when the edge is `EDGE_ENTER` | <code v-pre>{{ .IsEnterEdge .Edge }}</code> |
| `.IsExitEdge`      | Returns `true` when the edge is any exit edge (`EDGE_EXIT*`) | <code v-pre>{{ .IsExitEdge .Edge }}</code> |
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

PowerShell does not automatically use the exit code of the last native program as the exit code of a script run with `-File`. If a native program fails and Backrest should treat that as a hook failure, explicitly propagate its exit code at the end of the script:

```powershell
curl.exe -sf -m 5 -o check.txt http://127.0.0.1:9898/repo/config
exit $LASTEXITCODE
```

This is important for `ON_ERROR_CANCEL` and `ON_ERROR_FATAL`, which depend on the hook process returning a non-zero exit code. Some programs, such as `robocopy`, use non-zero exit codes for successful outcomes; handle those codes according to the program's contract before exiting if they should not fail the hook.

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
