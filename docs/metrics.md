# Metrics

[Prometheus page](#turn-it-on) and [built-in host charts](#metrics-history).

One `GET /metrics` page covers Brine's machine and paired hosts: deploys,
requests waiting for a person, unknown data, drift, snapshots and hosts. For CPU,
memory, disks and containers use node_exporter and cAdvisor.

## Turn it on

1. Turn on **Settings → General → Prometheus metrics**, or start with
   `--metrics`. It needs sign-in, is off at first and answers `404` while off.
2. **Settings → General → API access → Create key.** It is shown once and opens
   `GET /metrics` only, until replaced, revoked or your sign-in changes (then
   `up == 0`).
3. Put it alone in a file only Prometheus can read.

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

A scrape reads saved records and what Brine last saw; it contacts no host or
engine. Containers are read once a minute (ignored after 10 minutes); drift only
when someone opens a stack's page; snapshot results only from Brine's deploy
records. **A missing series means unknown, not fine.** Alert on `_readable` too.

## Metrics

All gauges. `host` is the paired host's name or `local`; duplicates get `#2`,
`#3`. Renaming starts new series; deleted stacks, removed hosts and their stacks
disappear.

| Metric | Labels | Value |
| --- | --- | --- |
| `brine_build_info` | `version` | 1 |
| `brine_findings` | `kind`, `severity` (`err`, `unknown`, `warn`) | How many [Needs attention](api.md#needs-attention) findings there are. No series for a kind with none. |
| `brine_findings_not_judged` | `source` | How many reads of it gave nothing to judge |
| `brine_stacks_readable` | | 0 leaves out all stack metrics |
| `brine_stack_info` | `host`, `stack` | 1 |
| `brine_stack_records_readable` | `host`, `stack` | 0 leaves out record metrics |
| `brine_stack_last_deploy_info` | `host`, `stack`, `result` | `succeeded`, `failed`, `declined`, `cancelled`, `running`, `no_answer`, `unknown` |
| `brine_stack_last_deploy_timestamp_seconds` | `host`, `stack` | When sent |
| `brine_stack_operation_unanswered` | `host`, `stack` | 1: no answer past the deploy timeout |
| `brine_stack_operation_outcome_unknown` | `host`, `stack` | 1: unknown, unacknowledged |
| `brine_stack_update_interrupted` | `host`, `stack` | 1: set-aside containers and nothing running |
| `brine_stack_data_unknown_services` | `host`, `stack` | Count |
| `brine_stack_snapshot_removals_unfinished` | `host`, `stack`, `result` | `failed` or `unknown` |
| `brine_stack_drift_info` | `host`, `stack`, `state` | `matches`, `restored`, `rolledback`, `pulled`, `secret_files`, `changed`, `unknown`, `unchecked` ([drift](deploying.md#drift)) |
| `brine_stack_drift_check_timestamp_seconds` | `host`, `stack` | When checked |
| `brine_service_last_save_info` | `host`, `stack`, `service`, `result` | `saved`, `failed`, `unknown` |
| `brine_service_snapshot_timestamp_seconds` | `host`, `stack`, `service` | Newest saved snapshot |
| `brine_service_update_info` | `host`, `stack`, `service`, `state` (`available`, `current`, `pin_outdated`, `cannot_tell`) | 1. No series until the stack's current deploy has been checked for [newer images](deploying.md#newer-images). |
| `brine_stack_update_check_timestamp_seconds` | `host`, `stack` | When the oldest of those answers was asked for. A registry that is backing off keeps its old time. |
| `brine_stack_backup_readable` | `host`, `stack` | For stacks with a [backup](stack-backups.md) |
| `brine_stack_last_backup_info` | `host`, `stack`, `result` | `succeeded`, `failed`, `did_not_run`, `skipped`, `unknown`, `queued`, `running` |
| `brine_stack_last_backup_timestamp_seconds` | `host`, `stack` | When queued or due |
| `brine_stack_last_backup_success_timestamp_seconds` | `host`, `stack` | On the current target |
| `brine_host_connected` | `host` | 1: agent connected |
| `brine_host_refused` | `host` | 1: Brine refuses it |
| `brine_host_agent_version_match` | `host` | 1: same release as Brine |
| `brine_host_last_seen_timestamp_seconds` | `host` | Since Brine started |
| `brine_host_containers_timestamp_seconds` | `host` | Last container read |

### Findings

Read `brine_findings` and `brine_findings_not_judged` together: **no findings
series is all clear only for what was looked at.** `source` is what was not read
or could not be, such as `containers` or `deploys`, counted once for each host
where each host has its own. What is switched off is left out. `disk` readings come
from [Metrics history](#metrics-history), so with that off `disk` is counted here.

As on the page, containers in none of Brine's stacks are not counted, and neither
are drafts, people waiting or the switches. No series names a stack or a host.

## Example alert rules

In Grafana use each `expr` as an alert query.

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
      - alert: BrineFindsSomethingWrong
        expr: brine_findings{severity="err"} > 0
        for: 5m
      - alert: BrineCannotJudge
        expr: brine_findings_not_judged{source!="disk"} > 0
        for: 15m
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

Rotating a secret sets `secret_files` until the next deploy, so it is not in
`BrineStackNeedsAttention`; add it if you want to hear about host-side edits. The
"too old" alerts cannot fire for a service or stack that has never succeeded.

## Metrics history

On by default; **Settings → Metrics history** turns it off and on. It records one
sample a minute per host, Brine's own included, into `metrics-history.db` in the
data folder (or `--metrics-history-dir`), and adds 1 h, 24 h and 7 d charts. Each
point is the average of its time, 1 to 30 minutes long; the number above a chart
is the reading of now, or before there is one the last recorded, with its time. A gap reads **not recorded**, never zero.

- About 0.85 MB per host per week. **Settings → Metrics history** shows the size.
- **Nothing is deleted to make room.** On a full disk, at
  `--metrics-history-max-pages` or when a write fails, the pages say why nothing
  is recorded, and recording goes on by itself once there is room.
- The owner can set there how many days are kept: older samples are deleted at
  once and every hour. An older Brine does not know the setting and deletes
  nothing.
- The owner clears samples older than 7, 30, 90 or 180 days or 1 year, per host
  or all, after a preview. The file does not shrink. API:
  `GET /api/metrics-history/clear?host=&older_than_days=` to preview,
  `POST /api/metrics-history/clear` with `{"host":"","older_than_days":90}`
  (empty `host` is all).
- A host removed and added again starts a new history; old samples are kept but
  not shown.
- Turning history off keeps what was recorded.
