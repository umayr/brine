# Control-plane offline backup and recovery

This runbook covers operator-managed backups of Brine's control-plane state. It is not a Brine backup feature and does not certify a backup or restore. Brine stores stack files and private control-plane data; Dill owns configuration and lifecycle (see [README](../README.md)). The container image bundles Dill v0.13.1 ([Dockerfile](../Dockerfile)). Adapt commands and storage handling to your deployment; untested steps below are operator procedures, not verified guarantees.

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

## If Down or Teardown fails

Dill can report an error after removing containers while leaving a stack network in place. Treat this as a possible partial change, not a no-op or successful teardown. Verify the selected target, inspect the affected containers and network attachments, and retain Dill's result before deciding whether to retry. Do not prune, remove an unidentified network, or restore source as a substitute for runtime recovery. See [Dill lifecycle failure guidance](https://github.com/umayr/dill/blob/v0.13.1/docs/lifecycle-failures.md).

For registry-specific strict-open and uncertain initialization behavior, see [target registry recovery cautions](../internal/targetregistry/README.md).