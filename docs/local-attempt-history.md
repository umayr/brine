# Local lifecycle attempt history

This is **off by default**. In an authenticated Linux Docker installation it records Brine-side observations for explicit Deploy, Start, Stop, Restart, Down, and Teardown requests on the local engine. It does not record remote or broker actions, direct container controls, CLI invocations, automation, or Down invoked as part of stack deletion.

1. Provision an empty directory owned by the service account, mode `0700`, on a trusted local filesystem. Use a canonical absolute path with trusted, non-writable ancestry, no symlinks or access/default ACLs, and keep it separate from Brine data and other configured state. For a container, use a persistent mount under an independent path such as `/attempts`.
2. Add `--local-attempt-history-dir /path/to/attempts --init-local-attempt-history` to a one-time invocation using the same service identity and configuration. The initialization option exits without starting Brine, and refuses nonempty directories. Remove only `--init-local-attempt-history` to start the server. An unavailable, missing or invalid configured ledger is a startup error, not permission to initialize it again.
3. Open a stack’s **History → Local lifecycle attempts** while signed in. The list is scoped to the current workspace registration. Deleting and recreating a stack with the same name does not link to the old registration’s evidence. If the workspace is fenced, use **Attempts** on the **Stacks** list; this read-only page does not clear the fence.

Brine records the launch boundary before spawning Dill, then the observed return when available. An absent terminal observation means **unknown**—it does not distinguish failure before spawn, interruption or partial changes. A returned error can have side effects. A return without error is not a health check or proof that the target is unchanged since then. No retry is sent and no recovery authority is granted. Inspect the same engine independently before deciding what to do next.

Actor is the authenticated Brine account (shared API-token use cannot identify an individual). The endpoint fingerprint labels configured connection settings, not an independently verified daemon identity. Source type and the workspace metadata timestamp are observations, not an immutable source revision. A matched input tag only records the existing Brine-managed input check; external edits and live state can still drift. Brine does not persist source bytes, plan bodies, credentials, command output or logs in this ledger.

The private ledger is limited to **512 attempts** with no automatic deletion. An unavailable or full ledger refuses a new recorded launch; existing reads, and other routes outside recording scope, are independent. After uncertainty, preserve the original evidence and stop the writer before offline administration. Do not edit the ledger or initialize a replacement to bypass a decision. Include the configured directory in the [offline backup](control-plane-recovery.md); restoring Brine state does not resolve unknown runtime effects.

## Deployed source revision

When the local attempt history and the source-revision archive are both enabled, a workspace stack's status line says which retained revision was last deployed (with a relative time, exact time on hover, focus and tap), and the History tab marks that revision. The marker is derived only from this ledger and, for a stack that deploys through a [host](hosts.md) or Brine's own agent, that host's deploy records, read together by time: the newer record decides, and an unknown in either stays unknown until a later success.

- Every local launch path is recorded: browser and API actions, and webhook-started deploy, start, stop and restart (actor `webhook`). A webhook launch is refused if the ledger cannot record it.
- A deploy records the retained revision only if the workspace files exactly matched the newest retained revision when it launched. Unretained edits record nothing.
- Only a deploy that Dill returned without an error advances the marker. A returned error keeps the earlier marker and adds a visible "last deploy failed" tag. An unknown, interrupted or lost-reply deploy (or Down or Teardown) shows "deployed revision unknown" with the reason in text, until a later deploy succeeds. A successful Down or Teardown shows "not deployed (removed)".
- A deploy still pending within the timeout shows "deploy in progress" with the previous revision as secondary text. Past the timeout it is unknown.
- "rN not deployed" (or "unretained edits not deployed") appears when the source is ahead of the marker and opens Plan.
- A deploy record names a retained revision the same way: only when the workspace matched the newest retained revision both before its files were read and after. A deploy record without one, including any made before Brine kept it, shows "deployed revision unknown". A failed deploy record keeps the earlier marker only when Dill reports that no resource was touched; a resource that failed may have changed the engine, so it makes the marker unknown. Deploy records made before the stack was created belong to an earlier stack of the same name and are not read for its marker.
- Git stacks and remote targets show nothing: their revision is a commit or a remote request, not a retained revision.
- Attention is unchanged: a failed or unknown last attempt already raises its own item. A stack with deploy records is decided by its newer record of either kind.

## Dill operation results

Local Start, Restart, Teardown and service-scoped Stop call Dill's `dill.operation/1` adapter, so an attempt can carry what Dill reported: the operation ID, the `outcome` (succeeded, changes, invalid_input, failed, cancelled, unknown) and the independent `effects` (none, complete, partial, unknown). The History page, Activity and Attention show these verbatim in the attempt evidence and in plain words; a failed attempt with `partial` effects is never presented as "nothing happened".

- **Success** is `succeeded`, effects `none` or `complete`, a zero exit status and no reported errors. Anything else is not success.
- **Unknown** covers an unknown outcome or effects, no valid terminal document (missing, malformed, truncated, oversized, a future version, or one that answers a different stack, operation or endpoint), a `succeeded` result with effects other than `none` or `complete`, a success contradicted by the exit status or a fixed error, and any other non-success that exits 0 (only a declined confirmation, `cancelled` with effects `none`, legitimately does). The text then says Dill's report is contradicted rather than repeating it. Unknown never advances the deployed revision.
- For a deploy, Down or Teardown, any operation that did not succeed but whose effects are not `none` (`complete` as well as `partial`) makes the deployed revision unknown, because the target no longer matches the earlier marker. A failure or cancellation with effects `none` keeps it.
- **Teardown** (observed on Dill v0.23.0) of a stack with a network or named volume ends `failed` with effects `partial`: containers and images are removed, retention of the network and volumes is reported as an error (the legacy `dill teardown` exits 1 for the same reason), and the deployed marker becomes unknown. Brine shows it as failed with the recovery guidance.
- For a stack that declares secrets, Start and Restart need its [secret files](secrets.md). A missing or unsafe file is refused with `SECRET_UNAVAILABLE`, outcome `failed`, effects `none`; Dill omits the stack and target from that report. Stop and Teardown need no files.
- Deploy, whole-stack Stop and Down use Dill's legacy commands, so those attempts carry no operation result. Dill's operation `up` (observed on v0.23.0) refuses stacks with jobs, dependency policies, declared volumes or privileged services, so Deploy cannot move to the contract yet; Stop and Down use label-only cleanup (no recipe, no protected-state admission).
- Webhook-started actions are recorded the same way.
- The result has no progress stream; Brine shows a summary of the reported outcome, effects and Dill's fixed error messages. Dill's stderr is never forwarded.

### Rollback warning: operation results

The ledger also gains an optional `operation` field (ID, outcome, effects) on attempts that Dill answered through the operation contract. Like `source_revision`, it makes the ledger unreadable to an older Brine from the first such attempt, and that Brine then blocks local launches. The same remedy applies: stop Brine and restore a pre-upgrade copy of the ledger directory before rolling back. Brine never removes the field itself.

### Rollback warning: source revision

The ledger gains an optional `source_revision` field on deploy records. A Brine version without this field refuses to read a ledger that contains it, and local launches are then blocked. Before rolling back to an older Brine, stop Brine and move or restore a pre-upgrade backup of the ledger directory, or disable local attempt history for the older version. Do not edit the ledger by hand.

## Restart counts

The Containers table (global and per stack) shows the engine's restart count for local containers. The engine list does not return it, so Brine inspects each container, at most 32 per request in parallel, caching counts for 30 seconds (restarting containers are always re-read). A count that could not be read, or a target that does not report it, shows a dash, never 0. Counts are cached for 30 seconds and shared by every page; when more than 32 are due, the oldest are refreshed first and the rest keep their last value for up to 5 minutes. A restarting container's Attention reason includes its count when known and above zero.
