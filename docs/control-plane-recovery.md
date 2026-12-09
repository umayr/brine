# Control-plane offline backup and recovery

This runbook covers operator-managed backups of Brine's control-plane state. It is not a Brine backup feature and does not certify a backup or restore. Brine stores stack files and private control-plane data; Dill owns configuration and lifecycle (see [README](../README.md)). The container image bundles Dill v0.17.0 ([Dockerfile](../Dockerfile)). Adapt commands and storage handling to your deployment; untested steps below are operator procedures, not verified guarantees.

## Scope and backup checklist

- [ ] Inventory the Brine version, image digest, bundled Dill version, service UID/GID, data directory, all bind/named mounts, configured external stores, and their mount paths. Record filesystem type and required ownership, modes, ACLs, xattrs, labels, and other platform constraints. Record key identities/locations, not key material in the inventory.
- [ ] Schedule downtime. Stop admission of new work, then quiesce **all** writers: Brine processes, browser/API edits, automation, and any external process touching these files/stores. Confirm every process is stopped; one Brine process must own a data directory. Do not copy a live, changing tree and call it consistent.
- [ ] With writers stopped, capture the complete private data directory and every configured external store and required key material as one coordinated recovery set. Include mount contents, not just mount-point directories. Inventory private configuration and credential files, workspaces (including Git metadata), operation evidence and webhook state, protection/broker state, the configured remote registry, and the source-history archive and key if enabled. Preserve ownership, modes, ACLs and required metadata; use storage tooling that can represent them. Keep credentials and keys encrypted and access-controlled, separate from ordinary inventories/logs, and limit access to authorized operators.
- [ ] Record backup time, component versions, mount/source mapping, tool and method, and any exclusions. Verify all expected components are present and readable without exposing secrets. Resume service only after capture is complete.

Brine private state can include source and operational metadata; do not assume the data directory alone recovers external dependencies. Optional encrypted source checkpoints are distinct from application data and require their archive and key; see [Stack source history](source-history.md). That archive retains eligible source bytes, not runtime state. Remote operation receipts/references are evidence about requests, not health checks or backups; see [remote deployment guidance](remote-agent-https.md).

## Recovery and synthetic restore drill

1. Create the drill backup from an isolated, disposable installation with synthetic data, keys and target enrollment. Restore into a separate disposable installation; do not copy or substitute production credentials. Block production network access, production engine sockets and external-store endpoints on both installations.
2. Restore the complete coordinated set, preserving recorded ownership, modes, ACLs, mount layout and key relationships. Do not initialize, regenerate, or replace missing/corrupt state to make startup succeed. Missing, unreadable, malformed, or inconsistent state is a stop condition: keep the instance offline, quarantine the recovery copy, investigate from a known-good backup, and do not retry destructive repair or infer success.
3. Start the recorded Brine/Dill versions in isolation. Check startup and authenticated read-only access to expected synthetic stacks/settings and source history if configured. Do not deploy, teardown, restore source, or submit/replay pending remote operations. Treat an UNKNOWN or unavailable remote result as unresolved; inspect the original target and journal per [remote guidance](remote-agent-https.md), never resubmit to resolve uncertainty.
4. Record observed versions, mounts, errors, and checks; destroy disposable resources and revoke synthetic credentials.

**Drill acceptance:** all expected components and keys are present; ownership/mode/ACL and mount checks match the inventory; isolated startup and read-only checks succeed; production reachability and operation replay are demonstrably blocked; unresolved/missing state remains fail-closed; evidence and cleanup are recorded. Any unmet check fails the drill. Do not describe a procedure as tested until this drill has actually passed.

### Remote enrollment during the drill

Copy the entire configured registry directory offline, including its private files and initialization markers, not just the target list. Restore with the same service identity and mount layout, then sign in with the recovered Brine credentials and open the original synthetic target’s inventory. A successful read from that target should use the restored pairing without re-enrolling. Stop the synthetic agent and verify Brine reports unavailable inventory rather than an empty list. On a separate disposable copy with missing registry state, verify Brine refuses startup without creating a replacement.

A restored enrollment does not roll back or recreate Dill’s target-side deployment journal or grant remote write authority. Never restore a stale target journal to clear an unknown request. The read-only drill does not qualify backup of separately provisioned deployment custody, provider stores, or application data.

## If Down or Teardown fails

Dill v0.17.0 reports failure when cleanup leaves an existing network in place, even if it removed the containers. **Teardown** also attempts image removal, but keeps existing named volumes and reports this rather than deleting them. A failure reports a problem, not the absence of effects; a lost or incomplete response leaves the outcome unknown.

1. Check the stack’s **Target** and retain the result output. If the response was lost, record when it happened and inspect the same engine rather than immediately retrying.
2. Open the stack’s **Containers** tab and verify the remaining resources on that engine. Compare the network ID and attachments and check volume identity and ownership with the engine's native read-only inspection. Do not infer resource absence from an unavailable view or infer ownership from a name alone.
3. If cleanup is still needed, prevent concurrent changes, verify ownership and any dependencies or backups before a separately reviewed operation. Do not prune or use stack **Restore** as a substitute for runtime or data recovery. See the pinned [Dill lifecycle failure guidance](https://github.com/umayr/dill/blob/v0.17.0/docs/lifecycle-failures.md).

For registry-specific strict-open and uncertain initialization behavior, see [target registry recovery cautions](../internal/targetregistry/README.md).

## If an earlier Plan is still open after a restart

Run **Plan** again against the current source and target. An earlier local Plan’s input tag is scoped to the Brine process that issued it. A Deploy request carrying that tag after a restart or managed-input change is rejected before launch. The tag is an optional stale-input check, not approval, a saved executable plan, or proof that live target state and external dependencies stayed unchanged.

If the original Deploy was interrupted or its response was lost, a new plan cannot resolve that request’s outcome. Inspect the original target and any retained request or attempt evidence before deciding what to do next. Do not resubmit just because the old tag expired.

## Prepared remote updates

This path requires a separately installed and explicitly configured managed Linux Docker agent with prepared deployment support, such as Dill v0.17.0. Updating the Brine image does not install or enable this on a target. Brine records the original request and candidate digest before submission. After an uncertain response, use **Verify original request** with the saved request ID on the original target. This checks Dill’s journal by GET and never fences, retries, or falls back to ordinary update. Missing status does not prove no effect. An unknown or partial outcome leaves the stack blocked; inspect the original agent and its journal before taking further action.

Once a prepared intent is recorded, an older Brine cannot read the manual deployment ledger, even if the intent has resolved. Older Dill also refuses a journal after the first prepared admission. Do not roll either binary back over those stores or delete records to restore write access. Preserve both stores and recover with compatible binaries.