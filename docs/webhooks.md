# Webhooks

Brine owns event delivery and automation admission; Dill owns planning and execution. The Dockerfile bundles Dill of Brine's own version with Pkl **0.31.1**. An accepted request, a delivered notification, and a successful execution are three independent facts.

## Daily stack operations

On a manager configured for webhooks, open **Settings → Webhooks → Incoming triggers → Create trigger**. Choose a stack, target and action, then set **Local time** and an IANA **Time zone**. Review the time and grant before confirming. Leave time blank for an ordinary signed webhook. A trigger for this machine keeps the same target whether its Plan, Deploy and Stop run through the dill program or through Brine's own agent (see [Automation for host stacks](hosts.md#automation-for-host-stacks)); start, restart and Git sync stay on the dill program. A daily schedule has no usable incoming URL or signing credential. To change between scheduled and signed invocation, create a new grant. Both use the same target admission, expiry, queue and inspection rules; scheduling a deploy cannot approve it. A stack whose target is a paired host offers that host as the target, with Plan and Deploy (and Git sync for Git stacks); see `docs/webhooks-support.md` for what is refused and why.

The worker considers only a newly observed minute. It does not backfill missed minutes while stopped or busy, or dispatch late if revalidation crosses the minute boundary. A spring-forward gap is skipped and a repeated fall-back minute shares one local-date idempotency key. **Recent requests** shows observed slots, including conflicts with running, unknown or awaiting-review work. A queued schedule cancelled by restart is not replayed. Unobserved slots or a full history store do not produce a new history record, except that a [stack's backup](stack-backups.md) records a missed time. Edit, disable or delete to cancel queued work; an already admitted operation can finish. This mode schedules built-in actions only, not scripts.

## Enablement and key custody

Webhooks are off by default. First provision the key, then initialize a new, empty state directory with `--init-webhooks` plus all the settings below (and your explicit `--data-dir`). This offline command exits without contacting an engine or starting HTTP. It refuses existing state. Normal startup only opens initialized state: a missing database or lock is an error, never an empty installation.

Configure all of:

- `--webhooks-enabled`
- `--webhooks-dir /absolute/private/state`
- `--webhooks-key-file /absolute/separate/keys/webhooks.key`

Provision the encryption key independently: exactly **32 raw random bytes**, not 64 hexadecimal characters. Its regular file must be owned by Brine's effective user, readable by that user only (0400 or 0600), and have one link. Symlink and hardlink keys are rejected. Keep the key outside Brine's data directory and the webhook state directory, including through parent-directory aliases. Startup neither generates nor repairs keys. Back up state and key separately; losing the key makes stored signing secrets unrecoverable. Replacing an existing encryption key is not signing-secret rotation and will fail startup.

Explicit initialization creates the state directory privately if absent; an existing directory must be owner-only 0700. Its SQLite database and sidecars must remain private regular files. Only one Brine process may hold this state directory at a time. Never place webhook state in stack source or Git repositories. Key directories and mount topology are trusted operator configuration: do not bind-mount or otherwise expose the key subtree beneath stack data. Brine resolves parent-directory symlinks but cannot protect against a privileged operator copying or remounting key material into source. Webhooks cannot be enabled with `--no-auth`.

Optional restart-only settings:

| Flag | Default | Limits |
|---|---|---|
| `--webhooks-max-pending` | 10000 | 1–100000; 0 selects default |
| `--webhooks-retention` | 168h | 24h–2160h; 0 selects default |
| `--webhooks-allow-private-cidr` | None | Repeatable, explicit private receiver subnets |

Private receivers require an operator CIDR allowlist. This never enables loopback, link-local, metadata services, multicast, or IPv6 transition-address bypasses. HTTPS is mandatory; URL credentials, query parameters, fragments, redirects, and environment HTTP proxies are not supported. DNS answers are checked and the dial is pinned to a permitted numeric address while TLS verifies the original hostname.

## Outgoing requests

Requests are JSON POSTs with:

- `Brine-Event-ID`: stable event identity.
- `Brine-Delivery-ID`: delivery identity; attempts are recorded separately.
- `Brine-Timestamp`: canonical Unix seconds.
- `Brine-Signature`: `v1=` followed by lowercase hexadecimal HMAC-SHA256.

The signed bytes are `timestamp + "." + raw_request_body`. The HMAC key is the UTF-8 text of the one-time signing secret shown by Settings. **Do not hex-decode that signing secret.** It is distinct from the raw 32-byte at-rest encryption key.

Receivers should authenticate the raw bytes before decoding, enforce a five-minute timestamp window, and deduplicate by event ID. Delivery is at least once, not globally ordered or exactly once. A timeout can mean the receiver processed the event but its acknowledgement was lost.

Only HTTP 2xx marks delivery complete. Network errors, 408, 429, and 5xx receive bounded backoff and jitter; `Retry-After` is bounded. Automatic attempts stop after eight attempts or 24 hours. Attempts are reserved durably before sending, so crashes cannot evade the budget. Other responses require operator intervention. Receiver response bodies and raw network errors are not stored in history.

Pausing retains the existing backlog and stops queuing new matching events. Changing the destination generates a new signing key and cancels old pending deliveries; queued payloads never move to another receiver. Rotating the signing secret also cancels pending old-key deliveries. Already admitted in-flight requests may finish. Redelivery is explicit, preserves event identity and attempt history, and never reruns a lifecycle operation. Retired destinations or credentials cannot be redelivered.

Event payloads carry allowlisted metadata, with Source independent of Target. They do not contain source contents, environment values, credentials, raw logs, or receiver bodies. Unknown and unavailable are not successful outcomes. A source Restore is not a deployment, volume restore, or secret restore.

Lifecycle notifications are journaled for every deploy, start, stop, restart, down and teardown that Brine's agent is sent, whether from the UI, the API, Git auto-deploy or an incoming trigger, for a stack on this machine or on a paired host. Each operation has one `operation.accepted` and `operation.started` when the request is sent, and one terminal event (`operation.completed`, `operation.rejected` or `operation.outcome_unknown`) carrying the outcome Dill reported. The action is named as a trigger names it (`deploy` for Dill's `up`, otherwise the recorded action), and Source is Workspace or Git. Variables, secrets and engine output never appear. An unknown outcome stays unknown: a later answer from Dill does not add a second terminal event. A failed run whose previous containers were put back is a failure with reason `rolled_back`; a recovery is the action `recover`. A terminal event of an operation that saved, restored or deleted saved data carries `snapshots`, a list of `{"service", "operation", "state", "id"}`: the operation is `save`, `restore`, `expire` (an old snapshot passed the recipe's keep rule; its data is still stored) or `remove` (an expired snapshot's data is deleted), and the state `saved`, `restored`, `expired`, `skipped`, `not needed`, `failed`, `unknown`, `not attempted`, or for `remove` `removing`, `removed`, `remove_failed` or `remove_unknown` (at most 16 entries). `id` is the snapshot's, absent when there is none. A failed or unknown removal does not fail the operation, so read these entries even when it succeeded. A journal failure is logged and never changes, delays or repeats the deploy. Git synchronization uses `git.sync.started`, `git.sync.completed`, `git.sync.failed` (a definite admission failure), and `git.sync.outcome_unknown` (the source may have changed but confirmation is unavailable). The explicit unknown event extends the original proposal so subscribers never receive a false failure signal. Successful sync events retain the reported `changes_detected` boolean, including false; uncertain results leave it unavailable rather than inventing no change.

Stack registration commits produce `stack.created`, `stack.updated`, and `stack.deleted`. These describe committed metadata, not every attempted or partially failed filesystem write. Retained source-lineage commits additionally produce `source.revision_created`; a reviewed workspace source exchange produces `source.restored`. Unreferenced archive objects and staging directories are not revisions or stack registrations. Source-only events have Target kind `none` and never imply an engine action.

The private `meta.json` event head closes the metadata-commit-to-outbox crash window and preserves successive rapid changes. Recovery requires a readable matching stack incarnation and exact commit marker, or confirmed registration absence under an intact inventory root for deletion. Missing inventory roots, unreadable metadata, and unresolved Restore fences remain unconfirmed; they never become successful or deleted events. Restore cleanup uncertainty retains the existing source recovery fence rather than publishing success prematurely. Recovered events set `reconciled: true` without replacing the original source-only reason. Terminal internal journal rows can be reclaimed after immutable event fanout; delivery/deduplication history keeps its own retention. External filesystem writers and disabled capture are not an audit source.

HTTPS targets were removed, so no `target.*` event is emitted for them. A trigger bound to an old HTTPS target is shown disabled and refused with `target_retired`; see [old HTTPS targets](hosts.md#old-https-targets).

## Runtime observations

When local runtime observation is configured, Brine samples its existing read-only engine adapter every five seconds (ten-second overall budget, five-second engine-read budget, at most 256 containers). This server-side notification sampling is independent of browser Live Updates. `container.state_changed`, `container.health_changed`, `stack.health_changed`, and local `target.connectivity_changed` describe accepted observations, not engine commands or exhaustive engine-event history. First sight establishes a baseline; no synthetic initial change is sent. Snapshot advancement and transition journaling are atomic, so delivery backpressure never advances a baseline without durable notification intent.

Observation payloads have `previous`/`current` availability plus nullable reported values. Reported empty strings remain reported empty; failed reads and missing membership become unavailable, never stopped, removed, or healthy. Docker health uses structured inspection fields, not status text or health-command output. Explicitly absent/disabled health checks are `not_configured`. Aggregate health requires observed local membership, every container running, and every health check reported healthy/starting/unhealthy; unchecked, unknown, inconsistent, or partial membership cannot produce healthy. Fully observed unhealthy takes precedence over starting. A workspace alone does not establish a local execution target; remote-owned and unresolved manual deployments are excluded from local stack association. Stack association uses managed runtime labels and does not attest a deployed source revision.

Baselines and pending transition intents are bounded separately. Inactive unavailable baselines expire under retention without dropping committed transition intents; retained active baselines refresh. Capacity exhaustion is explicit. Sampling is joined on shutdown; its running/unavailable/stopped/disabled diagnostic is separate from delivery and trigger workers and never attests workload health. Registration events do not supply runtime or capability evidence.

### Paired hosts

With `--agents-enabled`, Brine also observes each paired host, from the [background read](hosts.md#background-reading) about once a minute, so a change and its undoing between two reads is not seen. The same four event types are sent, with the same availability values, first-sight baseline, 256-container limit and exclusion of unresolved manual deployments and remote Git policies. The target is the host: kind `host`, the ID that host triggers use (`host_` and the host's ID) and the host's name. A stack is associated only when it deploys to that host and the container carries its managed labels. Health is read for each container, within 20 seconds for a host.

A host that cannot be read (disconnected, refused, timed out, or its engine not answering) is one `target.connectivity_changed` to unavailable. Unlike this machine's sample, it sends no container or stack events: what was last seen is kept, nothing is reported as stopped, and once the host is readable again only what differs from before is sent. In the two minutes after Brine starts, no host is reported unreadable, since agents are still reconnecting; a restart sends nothing for what has not changed. A revoked host is not read again and sends no further observation; what was already queued is still delivered. Outgoing endpoints are limited by stack, not by target: one limited to stacks receives no connectivity events, as on this machine.

## Incoming requests

A trigger grants one action on one immutable stack/target binding. It uses its own signing secret, not Brine's general API token. POST JSON to the exact `/hooks/{trigger_id}` URL:

```json
{"id":"your-stable-unique-request-id"}
```

Supply `Content-Type: application/json`, `Brine-Timestamp`, and `Brine-Signature`, using the same signing algorithm above. Maximum body size is 4096 bytes. No action, target override, source path, shell command, variable, or secret value can be supplied in the request body. Query-string authentication is not supported.

A valid request returns HTTP 202 with its durable acceptance record. Repeat the identical body, with a fresh timestamp/signature, to retrieve that request's current record without executing it again. Reusing the ID with different bytes or a changed grant returns a conflict. Disabled, expired, revoked, or rebound credentials do not authorize new requests. A changed stack/action/target generates a new key and invalidates queued grants.

Admission is checked again immediately before execution. Existing source protection, ownership, target capability, and review rules still apply. An incoming request never fabricates a browser session or approves a reviewed operation. Available action/binding choices are supplied by the dispatcher; an unavailable option is not an execution fallback.

Settings → Webhooks → Incoming triggers → **View all unresolved requests** lists accepted, running, unknown and awaiting-review records independently of the latest 200 requests and deleted triggers. Pages use stable request identity ordering, not execution priority. Refresh from the first page to discover newly admitted records behind the current cursor. Authenticated API readers can use `GET /api/webhooks/requests?unresolved=1` and pass the returned `next_cursor` as `cursor`; each page contains at most 200 records. Inspection keeps its exact binding, request and updated-time checks and never executes anything.

Trigger discovery distinguishes known ineligible bindings from unavailable target probes. Partial discovery retains verified local/remote choices and warns that omitted targets may be unavailable, not permissionless. Each paired host is asked once per discovery, all hosts at the same time, and its answer serves all its stacks; a host that does not answer in time leaves its stacks offered without stop and marks the list partial, without affecting other hosts' stacks. Discovery is not an authority cache: save, admission and execution still revalidate the exact binding. One-time signing-key responses are discarded from presentation after navigation, another dialog, or pagehide; rotate the intended integration again if its key was not captured. Keys are never persisted in browser storage.

One active or uncertain request occupies a stack/target binding. After a crash, an executing request becomes **unknown** and is never automatically replayed. Unknown and awaiting-review records keep the binding blocked until an authenticated operator reviews the exact request and independently inspects the target. The inspection acknowledgement releases Brine's block only; it does not change the reported outcome, retry, approve, deploy, or restore anything. Queue status and reported operation outcome are separate: a history-write failure can retain an unknown/blocked queue disposition alongside a received success or failure outcome. A known-stopped worker refuses new admissions while authenticated duplicates remain readable.

## Management and diagnostics

Settings → Webhooks manages endpoints and triggers, displays delivery/request history, and offers a synthetic `webhook.test` connectivity event. Test acceptance is not successful delivery, and a successful delivery test does not verify lifecycle integration.

Configuration changes and secret display require a browser session and CSRF protection. Authenticated API reads do not expose signing keys. Keys are shown only once after creation/rebinding/rotation and are cleared from the page when dismissed. Worker liveness is reported separately; a stopped worker does not imply an empty queue or a failed deployment.

History and deduplication are bounded by configured retention. Unresolved unknown/awaiting-review incoming records are retained until inspection. Queue or journal exhaustion refuses new work explicitly rather than dropping it or inventing successful delivery.

## Verification boundaries

See [source/target support and evidence limits](webhooks-support.md). Retained remote ownership evidence stays excluded from local incoming execution after policy disable or request inspection; neither is an explicit local target handoff.

The disposable `brine-fixture --synthetic-webhooks` mode exercises production management handlers and ephemeral storage. It deliberately does not start delivery workers, send network requests, or run Dill. Its pending test deliveries are real queue records, not fabricated receiver acknowledgements. Browser checks against that fixture are UI verification, not end-to-end execution qualification.
