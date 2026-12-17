# Direct remote deployment over HTTPS

A paired target is read-only by default. The bundled and qualified version is [Dill v0.23.0](https://github.com/umayr/dill/releases/tag/v0.23.0) with Pkl 0.31.1 (see `Dockerfile`). Install that version and follow its [HTTPS agent guide](https://github.com/umayr/dill/blob/v0.23.0/docs/host-agent-https.md) for host-local enablement. Updating Brine's bundle does not update a remote agent. Pairing supplies a monitor credential only. Ordinary remote deployment additionally requires the operator-provisioned [separate deployment custody index](webhooks.md#separate-remote-deployment-credentials), exact current enrollment binding and matching named host grants. Never substitute a monitor or webhook-signing credential. Rotation or re-pairing invalidates held approvals. The independently provisioned [central broker path](broker-secrets.md) has its own grants and reviews, not a fallback. Brine pins the leaf certificate and validates its lifetime before sending credentials; verify the reusable pairing bundle out of band. Forgetting a target does not revoke host tokens.

## Agent upgrade and downgrade (Dill v0.23.0)

- **Upgrade:** finish or discard open remote reviews first. A v0.23.0 agent keys its digests, so it refuses a review made before the upgrade. Brine bundles v0.23.0, which never reports why it refused; Brine cannot tell that refusal from a lost reply and reports the operation as not confirmed (see [Coded refusal before admission](#coded-refusal-before-admission)). Use **Check and fence request** on the original request, then review again. Upgrading recreates no container, and journal entries stay readable.
- **Downgrade:** the agent and `dill broker-local` record their journal in a `.journals` file in the staging root. An older Dill refuses uploads while that file exists, so remove it before downgrading an agent, or the Dill used by a local broker. If `dill agent staging-reclaim` was interrupted, rerun it first. See Dill's [snapshot staging guide](https://github.com/umayr/dill/blob/v0.23.0/docs/snapshot-staging.md).

## Coded refusal before admission

Dill v0.24.0 and later agents answer a stale or ineligible `apply`, `journal-apply`, `checked-apply`, `remove`, `start`, `stop` or `restart` with HTTP 409 and a small JSON body naming a fixed code, sent before the request ID is reserved and before any engine change. Brine accepts only the exact body (`STALE_REVIEW`, `REVIEW_UNAVAILABLE` or `NOT_ELIGIBLE`, effects `none`, `application/json`, bounded size, no extra keys) and then shows it as **not admitted**, not as unknown or successful:

- `STALE_REVIEW`: "Review is out of date. Nothing was started. Review again."
- `REVIEW_UNAVAILABLE`: "The agent could not reproduce the review. Nothing was started. Review again."
- `NOT_ELIGIBLE`: "This stack is not eligible for that operation on the target. Nothing was started. Review again."

Brine closes that attempt's local recovery record (the record is kept) so a fresh review can proceed, and never reuses the request ID. Activity records the attempt as rejected, not unknown. For Git auto-deploy, a refusal blocks automation like a verified fence: the pending request is cleared, automation is disabled and the commit is not resubmitted. Any other `409` (including `deployment busy`), a missing or malformed body, another status or code, a wrong content type, or any v0.23.0 reply stays an unknown outcome as before. The attended-history flow (local history enabled) and the prepared-update flow keep treating a refusal as unknown on the page and in Activity, because their local history has no not-admitted record. A refusal is trusted only on journal-bound requests; the unbound legacy apply and remove stay unknown. The status link and request ID are hidden after a refusal, because Dill holds no record of that ID. Activity lists such a manual request as Refused, nothing started.

## Manual deployment and removal

1. On **Remote hosts**, pair the agent, then choose **Deploy a project** on the target. Enter a Brine project name and review the captured file list. Brine does not transfer `.git`, Brine metadata, or effective Brine variables. Git subfolders are not supported here.
2. Confirm transfer. Brine sends the exact captured bytes, checks the catalog manifest, and requests a qualified preview. A preview is not authorization and must not be treated as a sandbox: trusted Pkl runs on the target with the agent account's privileges. Snapshots can contain secrets.
3. On a write-enabled target, confirm **Create stack** or **Update stack** separately. Creation cannot adopt existing resources. An update must match the exact managed container and network IDs; it can add services but cannot omit managed services. The engine must already have the selected images. Docker has no immutable volume ID, so updates that would attach an existing named volume are refused.
4. For removal, enter the stack under **Preview removal** on the same target. The agent previews the last successfully deployed snapshot and requires the same managed identities. **Remove containers; keep data** retains the network, volumes, and snapshots. This is not a purge. The removal record prevents silently reusing the old names.

### Attended managed Stop

On the same target, enter **Managed Stop stack name** and choose **Preview Stop**. Review the reported resources and save **Open status link**, then separately confirm **Stop stack**. This uses Dill’s existing journal-backed Stop protocol and its last successfully managed source; it does not send or evaluate the current Brine workspace, redeploy, remove containers, or restore data. Stop is not a direct-local command or a fallback.

This first UI path requires a known, readable, unprotected Brine stack, no remote Git policy (even disabled), and a retained, settled manual predecessor on the same target and journal. If the prior manual request remains unresolved, inspect and reconcile that original request first; do not create a replacement journal. Git automation keeps its existing separately authorized lifecycle path. Operator/broker history authority, unknown or external ownership, missing recovery metadata and near-capacity journals are refused. Brine never adopts resources by name.

The target must explicitly advertise and grant `journal`, `stop-preview`, `stop`, `status` and `fence`, in addition to its existing deployment configuration. Brine requires separate deployment custody and binds the review to the enrollment, custody revision, journal, prior request and Dill selection. Missing capabilities or changed custody/ownership invalidate confirmation without an ordinary-command retry.

Brine durably records the original Stop intent before one submission. A lost reply, unknown result or partial effects keeps it unresolved; the target’s live running state is not a receipt. After a Brine reopen, use **Recover exact request** for a status-only lookup. **Check and fence request** is a separate authenticated confirmation: it cannot replay or cancel an admitted Stop. Only a matching safe terminal result (or verified non-admission fence) can settle the local intent. Preserve the original target and journal; cold copies do not inherit authority. A byte-identical offline copy of Brine's recovery ledger (the ledger, its provision marker and initialization directory, with Brine stopped) reopens with the same original requests and keeps their stacks fenced; a missing, truncated, symlinked or widely readable copy is refused and never read as empty. Brine cannot tell an **older** copy from the current one: restoring a stale ledger can forget a request sent after it was taken. Do not restore an older ledger over a newer one, and verify any uncertain request against the original target and journal.

### Check a manual deployment request

Before confirming, save the URL from **Open status link** and the request ID for the original paired target. If the browser closes or the response is lost, open that saved link while signed in. The lookup asks Dill about that exact request; it does not resubmit it. Do not use a replacement pairing or a new journal to infer what happened to the original request. See the [Brine status handler](../internal/remoteui/deployment.go) and the [Dill deployment status contract](https://github.com/umayr/dill/blob/v0.23.0/docs/host-agent-https.md).

A missing result, including a `404` from the agent, an unavailable target, or a lost response does not prove there were no effects. If status is unavailable or Dill reports unknown or partial effects, inspect the original target and its journal before taking further action; do not submit another apply or removal to resolve the uncertainty. Use only the authenticated inspection or fence offered for that exact original request and journal. Inspection is not a replay; fencing cannot cancel an admitted deployment or turn an unavailable result into success.

The status link is not a deployment timeline. Even a recorded success describes that request, not current stack health or whether the original source and images are still available. Brine does not currently offer a reviewed redeploy from a previous status result or restore database or volume data. Use disposable native Linux Docker targets to qualify the feature before relying on it.

## Remote Git auto-deploy

Under the same paired host, open **Remote auto-deploy settings** for a root-level Git-backed Brine project with local auto-deploy off. Review the target and branch and explicitly authorize that repository to deploy without individual file review. One Brine process owns the data directory. Dill never fetches Git or receives Git credentials.

Once enabled, Brine polls the configured branch about once a minute. It builds a bounded snapshot directly from the fetched commit's objects, not from the editable stack checkout. It rejects symlinks and submodules. The initial tip can create the stack; later unseen commits use the same staged manifest, preview and exact-ownership checks as manual updates. Brine records the attempted commit and request ID before sending a deployment. It does not retry an ambiguous upload or apply, or submit the same recorded commit again for that source and target. A restart looks up the same pending request. Brine retains exact attempted Git object IDs in the existing policy metadata, including across disable/re-enable for the same authorization. At 90% of its 1 MiB attempt-history budget, the settings page warns; at the limit Brine stops recording or sending new attempts rather than forgetting old commits. Brine also pauses if Dill warns that its deployment journal is near capacity. Preserve both histories; never delete one to resume automation. Disabling automation does not erase unresolved requests or remove deployed resources. Disable or reconcile automation before manual operations on that project.

### Recover a pending Git request

In **Remote auto-deploy settings**, note the exact pending request ID and the reported reason. A missing or unverified result will not clear the request. If the original journal is available, explicitly choose **Check and fence request**. Dill returns the existing status for any admitted request and does not cancel it. If Dill instead verifies that the request was never admitted, it durably forbids late admission. Brine then clears the pending request, disables automation, and retains the attempted commit in its deduplication history. Re-enable explicitly to consider future unseen commits. If the fence response is lost, Brine can observe the same durable fence by looking up that request; it does not automatically submit a fence or an apply.

Upgrade the Dill agent before deploying new Git commits: journal-bound submission requires the new agent. Legacy pending requests without a recorded journal ID can still look up a known outcome but cannot be fenced. Do not restore a stale copy of a deployment journal or use a fresh one as proof of non-admission. A full agent journal can still return existing outcomes but may not be able to record new fences.

## Remote container logs

From a verified target’s container inspection, **Show last 100 log lines** requests a bounded tail from the agent. Select **Follow live logs** before requesting the tail to also follow new output, for at most five minutes. Stop or leave the page to close the read. If the connection fails, any displayed output is incomplete. Start a new read explicitly after the target is reachable. It replaces the old view with a fresh tail; it does not resume from a cursor or prove there were no gaps. Brine does not archive remote container logs. Older output depends on the target’s logging driver and retention.

## Remote restart counts

The remote inventory shows each container's engine restart counter as `Restarts: N`. This needs a Dill agent that includes [umayr/dill#249](https://github.com/umayr/dill/pull/249) (the release after v0.24.0; no released Dill has it yet, and the bundled Dill does not). Brine asks for the count on every inventory page by adding `"restartCount": true` to the request. There is no capability string; support is found by trying.

- `Restarts: 3` is a measured count and `Restarts: 0` is a measured zero.
- `Restarts: unknown` means the agent answered `null` for that container (the engine did not report a valid value). It is never shown as 0.
- `Restarts: not reported by this agent` means the agent did not report counts: an older agent (it rejects the unknown request member with 400), an agent whose backend cannot report them (501), or a page that was too large with the member (413) and was repeated without it. This is different from unknown and from 0.

An agent that rejects the member is remembered as unsupported for its session epoch, so Brine stops sending the member to it until the agent restarts or is upgraded. A 413 is not remembered; the next refresh asks again. Each page is repeated at most once. An agent that already rejected the member receives exactly the request an older Brine sent. Counts are point-in-time engine values, not a health verdict, and a recreated container starts again from its own count.

## Remote container metrics

On a Linux Docker HTTPS monitor agent advertising `container-memory-v1` (including Dill v0.15.0), **Refresh memory** requests one snapshot for the selected managed container. It shows raw Docker memory usage in bytes and the engine observation time. Older agents report unsupported. Brine does not poll or retain remote samples beyond the current page. Resource limits in inspection are not usage measurements.

On an agent advertising `container-metrics-v1` (including Dill v0.17.0), **Refresh metrics** explicitly requests CPU usage relative to one logical core, raw memory bytes, cumulative network RX/TX bytes, and the engine observation time. Individual readings may be unavailable; a failed refresh does not replace the previous reading with zero. This is a separate monitor read with no polling, rates or retained history. See [prepared remote updates](control-plane-recovery.md#prepared-remote-updates) for the separately provisioned write path.

## Verification

`DILL_AGENT_HTTPS_BIN=/absolute/dill DILL_AGENT_HTTPS_SUBCOMMAND=1 go test ./internal/agentclient -run '^TestHTTPS'` exercises the combined agent over loopback against a synthetic Docker socket. The [Brine handler test](../internal/remoteui/deployment_test.go) covers exact transfer, explicit confirmation, Git intent persistence, and status recovery. The [agent client test](../internal/agentclient/deployment_test.go) covers missing or mismatched journal evidence for journal-bound lookups. These checks do not replace a real-engine deployment test.
