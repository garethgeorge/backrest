# Command Hook Examples

## Overview

Command hooks in Backrest enable you to execute shell commands in response to specific lifecycle events, extending Backrest's functionality. This cookbook provides practical examples of command hooks for various use cases.

## Error Behavior Configuration

When using command hooks with `CONDITION_SNAPSHOT_START`, you can control how Backrest responds to script exit statuses:

| Behavior          | Description                                                             |
| ----------------- | ----------------------------------------------------------------------- |
| `ON_ERROR_CANCEL` | Cancels the backup operation if script exits with non-zero status       |
| `ON_ERROR_FATAL`  | Treats non-zero exit as backup failure and triggers error notifications |
| `ON_ERROR_IGNORE` | Continues backup operation regardless of script exit status             |

## Unix/MacOS Examples

### Health Monitoring

#### Healthcheck Service Integration
Notify a health monitoring service (e.g., healthchecks.io) about backup status.

**Event:** `CONDITION_SNAPSHOT_END`  
**Error Behavior:** `ON_ERROR_IGNORE`

```bash v-pre
#!/bin/bash
{{ if .Error -}}
curl -fsS --retry 3 https://hc-ping.com/your-uuid/fail
{{ else -}}
curl -fsS --retry 3 https://hc-ping.com/your-uuid
{{ end -}}
```

#### Spooky Particles Check-in
Send start, success and failure pings to a [Spooky Particles](https://spookyparticles.com/docs/check-ins) check-in. The ping link accepts a `/start` ending, a bare link for success and a `/fail` ending. A POST body is kept as the run's note, so the error message is sent along with the failure.

**Event:** `CONDITION_SNAPSHOT_START`  
**Error Behavior:** `ON_ERROR_IGNORE`

```bash v-pre
#!/bin/bash
curl -fsS -m 10 --retry 3 https://spookyparticles.com/api/ping/your-token/start
```

**Event:** `CONDITION_SNAPSHOT_END`  
**Error Behavior:** `ON_ERROR_IGNORE`

```bash v-pre
#!/bin/bash
{{ if .Error -}}
curl -fsS -m 10 --retry 3 --data-raw {{ .ShellEscape .Error }} https://spookyparticles.com/api/ping/your-token/fail
{{ else -}}
curl -fsS -m 10 --retry 3 https://spookyparticles.com/api/ping/your-token
{{ end -}}
```

### System Notifications

#### MacOS System Notifications
Display system notifications for backup events.

**Events:** `CONDITION_SNAPSHOT_END`, `CONDITION_PRUNE_ERROR`, `CONDITION_CHECK_ERROR`  
**Error Behavior:** `ON_ERROR_IGNORE`

```bash v-pre
#!/bin/bash
{{ if .Error -}}
osascript -e 'on run argv' -e 'display notification (item 1 of argv & " failed") with title "Backrest"' -e 'end run' {{ .ShellEscape .Task }}
{{ else -}}
osascript -e 'on run argv' -e 'display notification (item 1 of argv & " succeeded") with title "Backrest"' -e 'end run' {{ .ShellEscape .Task }}
{{ end -}}
```

### Pre-backup Checks

#### Internet Connectivity Check
Verify internet connection before starting backup.

**Event:** `CONDITION_SNAPSHOT_START`  
**Error Behavior:** `ON_ERROR_CANCEL`

```bash
#!/bin/bash
if ping -q -c 1 -W 1 google.com >/dev/null; then
  echo "Internet connection is up"
  exit 0
else
  echo "Internet connection is down"
  exit 1
fi
```

#### Directory Existence Check
Ensure backup target directory exists.

**Event:** `CONDITION_SNAPSHOT_START`  
**Error Behavior:** `ON_ERROR_CANCEL`

```bash
#!/bin/bash
if [ -d /path/to/backup ]; then
  echo "Backup directory exists"
  exit 0
else
  echo "Backup directory does not exist"
  exit 1
fi
```

#### AC Power Check (macOS)
On macOS, use `pmset` instead of the Linux-only [Battery Level Check](#battery-level-check) below. This hook lets a backup start on AC power and retries every ten minutes while the Mac is on battery. Choose `ON_ERROR_CANCEL` to cancel the backup instead of waiting.

**Event:** `CONDITION_SNAPSHOT_START`

**Error Behavior:** `ON_ERROR_RETRY_10MINUTES`

```bash
#!/bin/bash
power=$(pmset -g batt) || exit 1
case "$power" in
  "Now drawing from 'AC Power'"*) exit 0 ;;
  *) echo "Waiting for AC power"; exit 1 ;;
esac
```

#### Battery Level Check
Verify sufficient battery level before backup.

**Event:** `CONDITION_SNAPSHOT_START`  
**Error Behavior:** `ON_ERROR_CANCEL`

```bash
#!/bin/bash
if [ $(cat /sys/class/power_supply/BAT0/capacity) -gt 80 ]; then
  echo "Battery level is above 20%"
  exit 0
else
  echo "Battery level is below 20%"
  exit 1
fi
```

### Filesystem Operations

#### BTRFS Snapshot Management
Create and manage BTRFS snapshots for consistent backups.

**Pre-backup Snapshot**  
**Event:** `CONDITION_SNAPSHOT_START`  
**Error Behavior:** `ON_ERROR_FATAL`

```bash
#!/bin/bash
btrfs subvolume snapshot -r /your-btrfs-filesystem /your-btrfs-filesystem/.backrest-snapshot
```

**Post-backup Cleanup**  
**Event:** `CONDITION_SNAPSHOT_END`  
**Error Behavior:** `ON_ERROR_IGNORE`

```bash
#!/bin/bash
btrfs subvolume delete /your-btrfs-filesystem/.backrest-snapshot
```

## Windows Examples

### GUI Notifications

#### Error Message Box
Display persistent error messages requiring user acknowledgment.

**Event:** `CONDITION_ANY_ERROR`

```sh v-pre
Add-Type -AssemblyName System.Windows.Forms
$options = [System.Windows.Forms.MessageBoxOptions]::ServiceNotification
$defbutton = [System.Windows.Forms.MessageBoxDefaultButton]::Button1
$buttons = [System.Windows.Forms.MessageBoxButtons]::OK
$icon = [System.Windows.Forms.MessageBoxIcon]::Error
$title = "Backrest"
$message = {{ .ShellEscape .Summary }}
[System.Windows.Forms.MessageBox]::Show($message, $title, $buttons, $icon, $defbutton, $options)
```

#### Warning Toast Notification
Show temporary warning notifications.

**Event:** `CONDITION_SNAPSHOT_WARNING`

```sh v-pre
Add-Type -AssemblyName System.Windows.Forms
$balloon = New-Object System.Windows.Forms.NotifyIcon
$balloon.Icon = [System.Drawing.SystemIcons]::Warning
$balloon.BalloonTipIcon = [System.Windows.Forms.ToolTipIcon]::Warning
$balloon.BalloonTipText = {{ .ShellEscape .Summary }}
$balloon.BalloonTipTitle = "Backrest"
$balloon.Visible = $true
$balloon.ShowBalloonTip(5000)
Start-Sleep -Seconds(5)
$balloon.Visible = $false
$balloon.Icon.Dispose()
$balloon.Dispose()
```

#### Success Toast Notification
Display temporary success notifications.

**Event:** `CONDITION_SNAPSHOT_SUCCESS`

```sh v-pre
Add-Type -AssemblyName System.Windows.Forms
$balloon = New-Object System.Windows.Forms.NotifyIcon
$balloon.Icon = [System.Drawing.SystemIcons]::Information
$balloon.BalloonTipIcon = [System.Windows.Forms.ToolTipIcon]::Info
$balloon.BalloonTipText = {{ .ShellEscape .Summary }}
$balloon.BalloonTipTitle = "Backrest"
$balloon.Visible = $true
$balloon.ShowBalloonTip(5000)
Start-Sleep -Seconds(5)
$balloon.Visible = $false
$balloon.Icon.Dispose()
$balloon.Dispose()
```
