# Control-plane backup and recovery

Brine can snapshot its own state while it runs, on demand and on a schedule. It is not a backup storage engine: it writes to a directory you choose, and your own tooling must keep those files off-host. Brine stores stack files and private control-plane data; Dill owns configuration and lifecycle (see [README](../README.md)). The container image bundles Dill v0.28.0 ([Dockerfile](../Dockerfile)). The [offline runbook](#offline-fallback-scope-and-backup-checklist) remains the fallback.

## Built-in snapshots

Off by default. Enable with authentication on:

| Flag | Meaning |
|---|---|
| `--backup-dir` | Absolute directory for snapshots, outside every state directory. Created 0700 if absent; an existing one must be 0700 and owned by the Brine user. |
| `--backup-keep` | Required, at least 1: verified snapshots to retain. |
| `--backup-interval` | Default 0 (manual only), otherwise at least `1m`, for example `24h`. The next run is one interval after the newest snapshot; an overdue one runs at startup. |

Take one now with the owner's API token; members and scoped keys are refused. `GET` on the same path returns the outcome history.

```sh
curl -X POST -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/backup
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/backup
```

### Settings → Backup

The same state is visible in the browser at **Settings → Backup** (also in the command palette). It shows the last run (result, relative time with the exact time on hover, manual or scheduled, snapshot name and the reported reason when it failed), the schedule, retention, the destination and the recorded history, newest first. **Back up now** starts one manual snapshot through the same runner as `POST /api/backup`; it needs an interactive owner browser session with a valid CSRF token, so API tokens, members and scoped keys cannot use it, and the button is disabled with a reason in those cases. Each run is recorded in the audit log as `backup.run` (a started entry, then a result entry), like `POST /api/backup`. Without JavaScript the form submit redirects back to the page and shows the result once, so a refresh does not start another backup. A run that finds another one in progress is reported as busy and records nothing; a failed run shows its reason. Without `--backup-dir` the page says backups are off and names the flags. If the history file cannot be read, the page and the attention queue say it is unavailable instead of showing success or an empty list.

The attention queue lists a scheduled run that failed and has not been followed by a success, a schedule whose newest successful snapshot is older than twice `--backup-interval`, and an unreadable history. Manual-only installs are never reported overdue. The restore drill is command-line only (below); the page shows no drill status.

Outcomes also go to the server log and to `history.json` in the backup directory (newest 100). There are no notifications yet ([#11](https://github.com/umayr/brine/issues/11)), so check them.

### What a snapshot holds

| Directory in the snapshot | Source |
|---|---|
| `files/data` | The data directory: stacks (including Git clones), recipes, variables, credentials, members, scoped keys, protection, quarantine, deployment and broker state, host deploy records (`host-deploys`) and Brine's own agent (`local-agent`: Dill's journal, its identity key and uploaded projects) |
| `files/registry` | Remote target registry, with its pairing credentials |
| `files/data/audit/audit.jsonl` (or `files/audit`) | The audit log, copied under its own append lock so a request in flight cannot tear it |
| `files/webhooks` | Webhook database and lock |
| `files/source-history` | Encrypted source revision archive |
| `files/local-attempts`, `files/restart-metadata` | Those directories, when configured |

`manifest.json` lists every file, directory and link with its mode, size and SHA-256, plus the stacks, accounts, targets, webhooks and source history that Brine's loaders found.

**A snapshot is secret material.** It contains the file-backed credentials, pairing tokens, stack source and Brine-generated keys inside the data directory (such as `secret-state`). Every directory is 0700 and every file 0600. Encrypt it before it leaves the host.

**Externally provisioned keys are not copied.** The manifest records only the paths of the webhook key, source history key, restart metadata key and deployment credential index. Back those up separately (and the token files the index names); without the webhook or source history key the matching state cannot be opened. A key inside a captured directory makes the snapshot fail.

### Consistency and refusals

Brine holds each stack's operation lock while copying, so stack actions wait briefly. SQLite databases are copied online through the connection that owns them. Every other file is read a second time afterwards; if anything changed, the attempt is discarded and retried, up to three times. The result is staged, restored once to a scratch directory, loaded, and only then renamed to `brine-<UTC time>`. So keep free space for two copies of your state.

A run fails, publishes nothing and leaves retention alone when a stack stays busy for 30 seconds, state keeps changing, a key or database cannot be captured safely, a file is unreadable or special (socket, device, pipe), or the loaders cannot open the copy. A crash can leave a `.partial-*` directory; it never counts and the next run removes it. Retention keeps the newest `--backup-keep` snapshots that still verify and never removes the newest one; a damaged snapshot is left for you to inspect.

The check detects writes; it cannot see a multi-step change by a process outside Brine that pauses for the whole capture. Do not edit state directories by hand while Brine runs.

The restore check inside each run needs safe ancestors: put `--backup-dir` somewhere without group- or world-writable parents (not under `/tmp`) and without extended ACLs.

### Restore drill

Run the same Brine version against a snapshot, with the keys provisioned:

```sh
brine --restore-drill /backups/brine-20260101T000000.000000000Z \
  --restore-drill-dir /srv/brine-drill \
  --webhooks-key-file /keys/webhooks.key \
  --source-history-key /keys-history/source.key
```

It verifies the hashes, recreates each directory under the new, empty target, opens them with Brine's loaders, prints what matched and exits non-zero on any mismatch or missing key. It starts no server, so it cannot deploy, deliver webhooks or contact a target or engine, which a second Brine on another port could. Loaders may apply their normal startup recovery to the drill copy; the snapshot is not changed. Remove the target afterwards: it holds the same secrets.

A drill proves the files load. It does not prove that your off-host copy, mounts or external keys can be recovered; restore those in the drill too.

### Recovering from a snapshot

1. Stop Brine. Keep the damaged state aside.
2. Run `--restore-drill` into an empty directory on the target host as the Brine user. Require it to pass.
3. Move each `<target>/<role>` directory to **its original path** (`sources` in the manifest). The source history archive is bound to its path and will not open elsewhere. Restore keys to their recorded paths. If webhooks lived inside the data directory, move `<target>/webhooks` back into it.
4. Start the same Brine and Dill versions and check as in the synthetic drill below. Pending webhook requests and uncertain deployments stay unresolved: inspect the original target, never resubmit.

A restore rolls back Brine's host deploy records and, for local stacks deployed through Brine's own agent, Dill's journal in `local-agent`, to the moment of the snapshot. Containers are not rolled back. Before deploying again, check on the engine what actually runs; a stack deployed after the snapshot is then reviewed as one Brine has no record of. The inventory says whether the agent's state folder and identity key are in the snapshot.

**Restore a snapshot onto one machine only.** The identity key travels with it, so two Brines started from one snapshot would share an identity and Dill's journal. Keep snapshots private (the files are 0600 and directories 0700, and a restore puts back each file's own mode).

### Not covered

- Application data: containers, volumes and databases ([Dill #44](https://github.com/umayr/dill/issues/44)).
- Remote agents' local state, including their deployment journals and staged projects, and any Dill or broker coordination directories outside the data directory.
- External keys, token files, operator policy files, secret providers, startup flags and environment (including credentials supplied that way), and Git remotes.
- Metrics history (not yet written by any release).
- Off-host copies, encryption of the snapshot and notifications.

## Offline fallback: scope and backup checklist

Use this when built-in snapshots are not enabled, refuse, or you also need ownership, ACLs or xattrs preserved; snapshots record file modes only.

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

Dill v0.23.0 reports failure when cleanup leaves an existing network in place, even if it removed the containers. **Teardown** also attempts image removal, but keeps existing named volumes and reports this rather than deleting them. A failure reports a problem, not the absence of effects; a lost or incomplete response leaves the outcome unknown.

1. Check the stack’s **Target** and retain the result output. If the response was lost, record when it happened and inspect the same engine rather than immediately retrying.
2. Open the stack’s **Containers** tab and verify the remaining resources on that engine. Compare the network ID and attachments and check volume identity and ownership with the engine's native read-only inspection. Do not infer resource absence from an unavailable view or infer ownership from a name alone.
3. If cleanup is still needed, prevent concurrent changes, verify ownership and any dependencies or backups before a separately reviewed operation. Do not prune or use stack **Restore** as a substitute for runtime or data recovery. See the pinned [Dill lifecycle failure guidance](https://github.com/umayr/dill/blob/v0.23.0/docs/lifecycle-failures.md).

For registry-specific strict-open and uncertain initialization behavior, see [target registry recovery cautions](../internal/targetregistry/README.md).

## If an earlier Plan is still open after a restart

Run **Plan** again against the current source and target. An earlier local Plan’s input tag is scoped to the Brine process that issued it. A Deploy request carrying that tag after a restart or managed-input change is rejected before launch. The tag is an optional stale-input check, not approval, a saved executable plan, or proof that live target state and external dependencies stayed unchanged.

If the original Deploy was interrupted or its response was lost, a new plan cannot resolve that request’s outcome. Inspect the original target and any retained request or attempt evidence before deciding what to do next. Do not resubmit just because the old tag expired.

## Prepared remote updates

This path requires a separately installed and explicitly configured managed Linux Docker agent with prepared deployment support, such as Dill v0.17.0. Updating the Brine image does not install or enable this on a target. Brine records the original request and candidate digest before submission. After an uncertain response, use **Verify original request** with the saved request ID on the original target. This checks Dill’s journal by GET and never fences, retries, or falls back to ordinary update. Missing status does not prove no effect. An unknown or partial outcome leaves the stack blocked; inspect the original agent and its journal before taking further action.

Once a prepared intent is recorded, an older Brine cannot read the manual deployment ledger, even if the intent has resolved. Older Dill also refuses a journal after the first prepared admission. Do not roll either binary back over those stores or delete records to restore write access. Preserve both stores and recover with compatible binaries.