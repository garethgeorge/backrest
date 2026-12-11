# API

Backrest provides a limited HTTP API for interacting with the backrest service. To use the API without a username and password authentication must be disabled. Otherwise, provide a username and password with basic auth headers. e.g. `curl http://localhost:9898/v1/<endpoint> -u USERNAME:PASSWORD`. Usernames and passwords consisting of upper and lower case letters (A-Z, a-z) and numbers (0-9) will work as is. Special characters may need to be escaped. e.g. single quotes in a password `-u 'user:p@ss\'w0rd'`

All of Backrest's API endpoints are defined as a gRPC service and are exposed over HTTP by a JSON RPC gateway for easy scripting. For the full service definition see [service.proto](https://github.com/garethgeorge/backrest/blob/main/proto/v1/service.proto).

To use the API from Node-RED without writing the requests yourself, see the [Node-RED cookbook](../cookbooks/node-red).

::: warning
Only the APIs documented below are considered stable, other endpoints may be subject to change.
:::

### Backup API

The backup API can be used to trigger execution of a plan e.g. 

```
curl -X POST 'localhost:9898/v1.Backrest/Backup' --data '{"value": "YOUR_PLAN_ID"}' -H 'Content-Type: application/json' -u USERNAME:PASSWORD
```
The request will block until the operation has completed. A 200 response means the backup completed successfully, if the request times out the operation will continue in the background.

The backup API can also be used to trigger backup plans sequentially. This hook will start the next backup plan immediately after this plan finishes (or fails):

**Event:** `CONDITION_SNAPSHOT_END`
**Error Behavior:** `ON_ERROR_IGNORE`

```
curl -X POST 'localhost:9898/v1.Backrest/Backup' --data '{"value": "ID_OF_NEXT_PLAN"}' -H 'Content-Type: application/json' -u USERNAME:PASSWORD -m 1 || exit 0
```

`-m 1 || exit 0` tells curl to _not_ wait for a 200 response, instead quickly exit with status 0, which allows the next plan to start running immediately.

### Operations API 

The operations API can be used to fetch operation history e.g. 

```
curl -X POST 'localhost:9898/v1.Backrest/GetOperations' --data '{}' -H 'Content-Type: application/json' -u USERNAME:PASSWORD
```

More complex selectors can be applied e.g. 

```
curl -X POST 'localhost:9898/v1.Backrest/GetOperations' --data '{"selector": {"planId": "YOUR_PLAN_ID"}}' -H 'Content-Type: application/json' -u USERNAME:PASSWORD
```

For details on the structure of operations returned see the [operations.proto](https://github.com/garethgeorge/backrest/blob/main/proto/v1/operations.proto).

::: warning
The structure of the operation history is subject to change over time. Different fields may be added or removed in future versions.
:::

### Status Endpoint

`GET /statusz` reports, for each plan, how long ago its last successful backup finished and how many backups succeeded in the last 30 days. It needs no authentication, so a monitoring tool (e.g. Uptime Kuma) can alert when backups stop succeeding.

The endpoint is disabled by default and answers `404` until enabled with the environment variable `BACKREST_STATUS_ENDPOINT=true` or the flag `--status-endpoint`.

::: warning
Anyone who can reach Backrest can read this endpoint once enabled. It reveals your plan IDs and their backup timing, nothing else.
:::

```
curl 'localhost:9898/statusz'
```

```json
{
  "plans": {
    "YOUR_PLAN_ID": {
      "seconds_since_last_success": 3600,
      "successes_last_30_days": 30
    },
    "NEW_PLAN_ID": {
      "seconds_since_last_success": null,
      "successes_last_30_days": 0
    }
  }
}
```

- `seconds_since_last_success`: seconds since the end of the plan's most recent backup with status success, or `null` if the operation history has none.
- `successes_last_30_days`: the number of backups with status success that started in the last 30 days.
- Backups that ended with a warning or an error don't count as successful. Only backups run by this Backrest instance are counted.

To get only some plans, add one or more `plan` parameters, e.g. `curl 'localhost:9898/statusz?plan=YOUR_PLAN_ID'`. If any of them is not a plan in the config, the answer is `404` with `{"error": "unknown plan"}`.

The numbers are computed at most once a minute, so a backup can take up to a minute to show up. If the operation history can't be read within 10 seconds, or the read fails, the answer is `503` with `{"error": "status unavailable"}`; the reason is in Backrest's log.

### Health Checks (Liveness & Readiness Probes)

Backrest provides two unauthenticated endpoints to monitor the application's state, specifically designed for orchestrators like Kubernetes or Docker Compose.

#### 1. Liveness Probe

**`GET /healthz`**

This endpoint checks if the core HTTP server is running and responsive. Use this for your `livenessProbe` 

* **Success Response:** HTTP `200 OK` with the plain text body `OK`.

#### 2. Readiness Probe

**`GET /readyz`**

It verifies that the configuration is successfully loaded into memory and that the internal database is responsive. Use this for your `readinessProbe`

* **Success Response:** HTTP `200 OK` with JSON body:
```json
{
  "status": "READY"
}

```


* **Failure Response:** HTTP `503 Service Unavailable` with a JSON body explaining the error:
```json
{
  "status": "DOWN",
  "reason": "operation log unavailable"
}

```
