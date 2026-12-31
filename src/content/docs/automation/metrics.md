---
title: Metrics and charts
description: Keep host charts in Brine, and let Prometheus alert on deploys, backups and hosts.
---

See host charts in Brine, and alert with Prometheus.

## See charts

Open a host for CPU, memory, disk and load: **Live**, **1 h**, **24 h** and **7 d**. Recording is on at first and takes about 1 MB per host per week.

:::caution
Under **Settings → Metrics history**, both **Keep history for** and **Clear history** delete old samples for good.
:::

## Connect Prometheus

The page covers deploys, backups and hosts. For CPU, memory, disk or container figures, use node_exporter and cAdvisor.

1. Turn on **Settings → General → Prometheus metrics**. Sign-in must be on.
2. Under **API access**, press **Create key**. It is shown once.
3. Put it alone in a file that only Prometheus can read.
4. Add this to your configuration:

```yaml title="prometheus.yml"
scrape_configs:
  - job_name: brine
    scheme: https
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/brine.key
    static_configs:
      - targets: [brine.example.com]
```

The key stops when you replace or revoke it, or change your sign-in.

## Add alert rules

```yaml title="brine-rules.yml"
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
      - alert: BrineBackupTooOld
        expr: time() - brine_stack_last_backup_success_timestamp_seconds > 36 * 3600
      - alert: BrineHostDisconnected
        expr: brine_host_connected == 0 or brine_host_refused == 1
        for: 5m
      - alert: BrineSnapshotTooOld
        expr: time() - brine_service_snapshot_timestamp_seconds > 7 * 86400
```

Change the ages to suit how often you back up and deploy. The two "too old" rules cannot fire for something that never succeeded.

## All metrics

All are gauges. `host` is the host's name or `local`. A missing series means **unknown**, not fine, so alert on the `_readable` metrics too.

| Metric | Extra labels | Value |
|---|---|---|
| `brine_build_info` | `version` | 1 |
| `brine_findings` | `kind`, `severity` | **Needs attention** findings |
| `brine_findings_not_judged` | `source` | What was not judged, so no finding is not proof |
| `brine_stacks_readable` | | 0 leaves out stack metrics |
| `brine_stack_info` | `host`, `stack` | 1 |
| `brine_stack_records_readable` | `host`, `stack` | 0 leaves out record metrics |
| `brine_stack_last_deploy_info` | `host`, `stack`, `result` | `succeeded`, `failed`, `declined`, `cancelled`, `running`, `no_answer`, `unknown` |
| `brine_stack_last_deploy_timestamp_seconds` | `host`, `stack` | When sent |
| `brine_stack_operation_unanswered` | `host`, `stack` | 1: no answer past the timeout |
| `brine_stack_operation_outcome_unknown` | `host`, `stack` | 1: unknown, not acknowledged |
| `brine_stack_update_interrupted` | `host`, `stack` | 1: containers set aside, nothing running |
| `brine_stack_data_unknown_services` | `host`, `stack` | Count |
| `brine_stack_snapshot_removals_unfinished` | `host`, `stack`, `result` | `failed`, `unknown` |
| `brine_stack_drift_info` | `host`, `stack`, `state` | `matches`, `restored`, `rolledback`, `pulled`, `secret_files`, `changed`, `unknown`, `unchecked` |
| `brine_stack_drift_check_timestamp_seconds` | `host`, `stack` | When checked, on opening the stack |
| `brine_service_last_save_info` | `host`, `stack`, `service`, `result` | `saved`, `failed`, `unknown` |
| `brine_service_snapshot_timestamp_seconds` | `host`, `stack`, `service` | Newest snapshot |
| `brine_service_update_info` | `host`, `stack`, `service`, `state` | `available`, `current`, `pin_outdated`, `cannot_tell` |
| `brine_stack_update_check_timestamp_seconds` | `host`, `stack` | Oldest of those checks |
| `brine_stack_backup_readable` | `host`, `stack` | Stacks with a backup |
| `brine_stack_last_backup_info` | `host`, `stack`, `result` | `succeeded`, `failed`, `did_not_run`, `skipped`, `unknown`, `waiting`, `running` |
| `brine_stack_last_backup_timestamp_seconds` | `host`, `stack` | When asked for, or else started |
| `brine_stack_last_backup_success_timestamp_seconds` | `host`, `stack` | When the save was sent, or the backup job ended |
| `brine_host_connected` | `host` | 1: connected |
| `brine_host_refused` | `host` | 1: Brine refuses it |
| `brine_host_agent_version_match` | `host` | 1: same release as Brine |
| `brine_host_last_seen_timestamp_seconds` | `host` | Since Brine started |
| `brine_host_containers_timestamp_seconds` | `host` | Last container read |

<details>
<summary>A chart or a metric looks wrong</summary>

In **Settings → Metrics history** you also turn **Recording** off. When the disk is full, recording pauses until there is room. A gap shows as **not recorded**, never zero.

With a revoked or stale key, Prometheus shows `up == 0`. A scrape asks no host, so what it says about containers can be a minute old or more. A rotated secret shows as `secret_files` drift until the next deploy. Renaming a host starts new series.

You can also start Brine with `--metrics` to turn the page on. The key opens `GET /metrics` only.

</details>
