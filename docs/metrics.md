# Prometheus metrics

Brine can serve one `GET /metrics` page that covers its own machine and every
paired host. It reports what only Brine knows: deploys, requests waiting for a
person, unknown data, drift, saved snapshots and hosts. For CPU, memory, disks
and containers use node_exporter and cAdvisor.

## Turn it on

1. Start Brine with `--metrics`. It is off by default, needs authentication, and
   answers `404` while off.
2. In **Settings → General → Scoped API keys**, choose **Read Prometheus
   metrics**, then **No end date** (or a lifetime of 1–90 days) and create the
   key. It is shown once and opens `GET /metrics` only.
3. Put the key alone in a file that only Prometheus can read.

Only a metrics key may have no end date; it works until you revoke it in the
same list or change the owner's credentials, which ends every key. Brine does
not record when a key was last used, so revoke one you cannot account for. Over
the settings API, send `"action": "create_key"`, `"scopes": ["metrics:read"]`,
`"no_expiry": true` and the current password, with no `ttl_days`. A key that has
ended shows as `up == 0`.

Scoped keys need a file-managed owner. With credentials supplied by flags or
environment variables, only the owner API token can read the page, and that
token can do everything.

A release before this one cannot read a key file that holds a metrics key, and
refuses every scoped key. Revoke the metrics key before going back.

## Scrape config

```yaml
scrape_configs:
  - job_name: brine
    scheme: https
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/brine.key
    static_configs:
      - targets: [brine.example.com]
```

## What a scrape reads

A scrape reads Brine's saved records and what Brine last saw. It never contacts
a host or an engine, plans, pulls or takes a stack lock. So some values are only
as fresh as Brine's last look, and each has a time beside it:

- Containers are read once a minute, on every machine. A read older than 10
  minutes is not used.
- Drift is checked when someone opens a stack's page, not in the background. It
  has no series until then, after Brine restarts, and after a new request.
- Snapshot and save results come from Brine's deploy records. A snapshot made or
  removed outside Brine is not seen.

**A missing series means unknown, not fine.** Alert on the value you need, and
on the `_readable` metrics.

## Metrics

All are gauges. `host` is the paired host's name, or `local` for Brine's own
machine. Hosts with the same name, or one named `local`, get `#2`, `#3` in the
order they were paired. Renaming a host starts new series. Deleted stacks and
revoked hosts disappear.

| Metric | Labels | Value |
| --- | --- | --- |
| `brine_build_info` | `version` | 1 |
| `brine_stacks_readable` | | 1 if Brine could list its stacks; 0 leaves out all stack metrics |
| `brine_stack_info` | `host`, `stack` | 1 |
| `brine_stack_records_readable` | `host`, `stack` | 1 if the deploy records could be read; 0 leaves out what they say |
| `brine_stack_last_deploy_info` | `host`, `stack`, `result` | 1. `result` is `succeeded`, `failed`, `declined`, `cancelled`, `running`, `no_answer` or `unknown`. No series if never deployed |
| `brine_stack_last_deploy_timestamp_seconds` | `host`, `stack` | When that deploy or update was sent |
| `brine_stack_operation_unanswered` | `host`, `stack` | 1 if a request has had no answer for longer than the deploy timeout |
| `brine_stack_operation_outcome_unknown` | `host`, `stack` | 1 if a request's outcome is unknown and not acknowledged |
| `brine_stack_update_interrupted` | `host`, `stack` | 1 if an update's set-aside containers are there and no request is running. No series without a current read |
| `brine_stack_data_unknown_services` | `host`, `stack` | Services whose data a restore left unknown |
| `brine_stack_snapshot_removals_unfinished` | `host`, `stack`, `result` | Expired snapshots whose [removal](snapshots.md#deleting-expired-snapshots) `failed`, or is `unknown`, and that no later deploy has removed |
| `brine_stack_drift_info` | `host`, `stack`, `state` | 1. `state` is `matches`, `changed` (changed outside Brine), `unknown` (the check failed) or `unchecked` (it cannot be compared) |
| `brine_stack_drift_check_timestamp_seconds` | `host`, `stack` | When that check ran |
| `brine_service_last_save_info` | `host`, `stack`, `service`, `result` | 1. The newest save of the service's data: `saved`, `failed` or `unknown` |
| `brine_service_snapshot_timestamp_seconds` | `host`, `stack`, `service` | When the request that made the newest saved snapshot was sent. No series if none is recorded |
| `brine_stack_backup_readable` | `host`, `stack` | 1 if the [backup](stack-backups.md) schedule and its runs could be read. No series for a stack without one |
| `brine_stack_last_backup_info` | `host`, `stack`, `result` | 1. The newest recorded backup: `succeeded`, `failed`, `did_not_run`, `skipped`, `unknown`, `queued` or `running`. No series before the first |
| `brine_stack_last_backup_timestamp_seconds` | `host`, `stack` | When that backup was queued, or, for a missed one, was due |
| `brine_stack_last_backup_success_timestamp_seconds` | `host`, `stack` | When the newest successful backup was queued. No series if none is recorded on the stack's current target |
| `brine_host_connected` | `host` | 1 if the paired host's agent is connected |
| `brine_host_refused` | `host` | 1 if Brine refuses to use the host |
| `brine_host_agent_version_match` | `host` | 1 if the agent last reported Brine's release. No series for development builds or before the agent reports |
| `brine_host_last_seen_timestamp_seconds` | `host` | When the agent last answered, since Brine started |
| `brine_host_containers_timestamp_seconds` | `host` | When Brine last read the containers, since it started |

A service removed from a stack loses its save series after the next successful
deploy.

## Example alert rules

Prometheus rules. In Grafana, use each `expr` as the query of an alert rule.

```yaml
groups:
  - name: brine
    rules:
      - alert: BrineDown
        expr: up{job="brine"} == 0 or absent(up{job="brine"})
        for: 5m
      - alert: BrineCannotReadItsState
        expr: brine_stacks_readable == 0 or brine_stack_records_readable == 0 or brine_stack_backup_readable == 0
        for: 5m
      - alert: BrineDeployFailed
        expr: brine_stack_last_deploy_info{result=~"failed|unknown|no_answer"}
      - alert: BrineStackNeedsAttention
        expr: >
          brine_stack_operation_unanswered == 1
          or brine_stack_operation_outcome_unknown == 1
          or brine_stack_update_interrupted == 1
          or brine_stack_data_unknown_services > 0
          or brine_stack_snapshot_removals_unfinished > 0
          or brine_stack_drift_info{state="changed"}
        for: 5m
      - alert: BrineSaveFailed
        expr: brine_service_last_save_info{result!="saved"}
      - alert: BrineBackupFailed
        expr: brine_stack_last_backup_info{result=~"failed|did_not_run|skipped|unknown"}
      # For daily backups. A success is not proof that a restore works.
      - alert: BrineBackupTooOld
        expr: time() - brine_stack_last_backup_success_timestamp_seconds > 36 * 3600
      - alert: BrineHostDisconnected
        expr: brine_host_connected == 0 or brine_host_refused == 1
        for: 5m
      # Adjust the age to how often you deploy: a snapshot is saved by a deploy.
      - alert: BrineSnapshotTooOld
        expr: time() - brine_service_snapshot_timestamp_seconds > 7 * 86400
```

`BrineSnapshotTooOld` cannot fire for a service with no recorded snapshot, nor
`BrineBackupTooOld` for a stack with no recorded success.
