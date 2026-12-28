# Prometheus Metrics

Backrest exports Prometheus metrics at `/metrics` on the same address as the web UI. When authentication is enabled the endpoint requires the same credentials as the UI; Prometheus can supply them with `basic_auth`:

```yaml
scrape_configs:
  - job_name: backrest
    static_configs:
      - targets: ["backrest-host:9898"]
    basic_auth:
      username: admin
      password: <password>
```

## Labels

| Label | Meaning |
| --- | --- |
| `repo_id` | ID of the repo the task ran against. `_unassociated_` when none. |
| `plan_id` | ID of the plan. System tasks (prune, check, scheduled forget, stats) use `_system_`. |
| `task_type` | `backup`, `forget`, `scheduled_forget`, `prune`, `check`, `stats`, `restore`, `index_snapshots`, `forget_snapshot`, `run_command`, `collect_garbage`, `hook`, `unlock`, `initialize`. |
| `status` | `success`, `failed`, `cancelled` (stopped by a user or by shutdown), or `retrying` (a failed attempt that will be retried). |

When the config is loaded, `backrest_tasks_run_total` is created at zero for the `success` and `failed` statuses of every scheduled task: `backup` and `forget` for each plan, and `prune`, `check` and `scheduled_forget` for each repo. Series for repos and plans removed from the config are deleted.

## Metrics

### Tasks

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `backrest_tasks_run_total` | counter | repo_id, plan_id, task_type, status | Number of task runs by outcome. |
| `backrest_last_task_completion_timestamp_seconds` | gauge | repo_id, plan_id, task_type, status | Unix time a task last finished with that outcome. |
| `backrest_last_task_status` | gauge | repo_id, plan_id, task_type, status | Outcome of the latest run: 0 success, 1 failed, -1 cancelled or retrying. |
| `backrest_task_duration_seconds` | histogram | repo_id, plan_id, task_type | Task run durations. |

### Backups

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `backrest_backup_processed_bytes` | gauge | repo_id, plan_id | Bytes processed by the latest backup. |
| `backrest_backup_added_bytes` | gauge | repo_id, plan_id | Bytes added to the repo by the latest backup. |
| `backrest_backup_file_warnings` | gauge | repo_id, plan_id | Files that could not be read during the latest backup. |

### Repos

Updated each time a stats operation runs on the repo.

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `backrest_repo_size_bytes` | gauge | repo_id | Stored size of the repo. |
| `backrest_repo_uncompressed_size_bytes` | gauge | repo_id | Uncompressed size of the repo's data. |
| `backrest_repo_snapshots` | gauge | repo_id | Number of snapshots. |

### Process

`backrest_build_info{version,commit}` is always 1. Standard `go_*` and `process_*` metrics are also exported.

### Deprecated

These will be removed in a future release.

| Metric | Replacement |
| --- | --- |
| `backrest_tasks_duration_secs` | `backrest_task_duration_seconds` |
| `backrest_backup_bytes_processed` | `backrest_backup_processed_bytes` |
| `backrest_backup_bytes_added` | `backrest_backup_added_bytes` |

## Example alerts

```yaml
groups:
  - name: backrest
    rules:
      # No successful backup for a plan in 26 hours.
      - alert: BackrestBackupStale
        expr: time() - backrest_last_task_completion_timestamp_seconds{task_type="backup", status="success"} > 26 * 3600
      # A plan has a backup that has never succeeded since backrest started.
      - alert: BackrestBackupNeverSucceeded
        expr: backrest_tasks_run_total{task_type="backup", status="success"} == 0
          and on(repo_id, plan_id) backrest_tasks_run_total{task_type="backup", status="failed"} > 0
      # Any task failed in the last hour.
      - alert: BackrestTaskFailed
        expr: increase(backrest_tasks_run_total{status="failed"}[1h]) > 0
```

Note that `backrest_last_task_completion_timestamp_seconds` resets when backrest restarts. `BackrestBackupStale` only fires once a plan has completed a backup since the restart.
