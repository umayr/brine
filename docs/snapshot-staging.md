# Experimental local snapshot staging

Opt in with `--staging-root /absolute/private/root`, an existing directory owned by the effective user with no group or other permissions. The root and **all its ancestors** must be trusted and protected from modification by untrusted users. Same-user processes are trusted. The private Unix socket is the sole authentication and authorization boundary: any process able to access it can stage files. This is a trusted local single-operator interface, **not proof of human review**. Brine must show the exact file list and obtain explicit confirmation before sending any bytes; this service cannot verify that consent. No evaluation, planning, deployment, secret delivery, remote execution, or other runtime action follows an upload.

Optionally add `--staging-catalog /absolute/private/catalog`, an existing distinct operator-owned private directory, to durably register each newly received stage's exact manifest before reporting success. Both roots, their ancestors, the filesystem and same-user processes must be trusted. A catalog registration error occurs after stage publication and is therefore UNKNOWN; the stage and any partial record are retained. Existing uncatalogued stages are not adopted. This option does not enable deployment. Without it, staging remains available but successful stages have no service-owned catalog record.

With a catalog, `GET /v1/snapshots/{stage_id}` revalidates its record and full stage, then returns `stage_id`, `manifest`, and `manifest_sha256`: the SHA-256 of the exact compact JSON bytes of the emitted `manifest` object, including field order. The metadata contains relative paths, lengths and content hashes, not file contents. Received files always use mode 0600 and directories mode 0700; modes are not part of the manifest. Health advertises `snapshot-manifest` only when configured. The endpoint shares staging's admission slot, caps its response at 4 MiB to accommodate the maximum escaped manifest, and returns unavailable rather than unverified data. Metadata and content hashes can themselves be sensitive and are available to socket-authorized clients. It neither evaluates the project nor authorizes deployment; external imports and target identity are not attested by the manifest.

With the staging option set, health adds `snapshot-staging`. Without it, health and status retain their original responses and POST fails closed. `POST /v1/snapshots` accepts `Content-Type: application/json` without parameters and no query. Example shape:

```json
{"schema":"dill.snapshot.v1","entrypoint":"main.pkl","files":[{"path":"main.pkl","bytes":"YWJj","length":3,"sha256":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}]}
```

Files are an exact ordered array. Paths are slash-separated portable relative paths validated by the receiver; entrypoint must exactly match a file. Bytes are standard padded base64, length is the decoded byte count, and SHA-256 is 64 lowercase hex characters. Unknown, duplicate or missing fields, invalid schema, invalid paths, collisions, wrong lengths or hashes are rejected. JSON bodies are limited to 24 MiB including base64 and JSON overhead; at most 1000 files, 255 directories including the root, 32 path components, 512 path bytes, 255 component bytes, 4 MiB per file and 16 MiB decoded total. One upload can run at once; concurrent uploads receive 429. Server read/write deadlines apply. A successful response is 201 with `status` set to `staged` and `stage_id` set to a 32-character opaque lowercase hexadecimal identifier. It never contains a filesystem path; errors do not include submitted paths or contents. Body and decoded data are held in memory within these bounds. Status operations have their separately documented resource limits.

**A timeout, disconnect or lost response has UNKNOWN outcome:** publication may already have succeeded even if the caller did not receive a response. Do not automatically retry. Operator inspection and reconciliation are required; this experimental manual interface provides no reconciliation API or idempotency guarantee, and the identifier is available only after a successful response. A retry can create another retained copy. A cancelled request receives a non-success response when still writable; cleanup failures also produce a fixed sanitized operator diagnostic even if the client disconnected.

Stages are private directories. An `.in-progress-` directory is incomplete; a `snapshot-` directory has been published with no-replace rename after validation, file syncing and bottom-up directory syncing. The publication parent is synced before success is returned. Durability depends on the operating system and filesystem honoring sync operations; this is not an atomic source snapshot. A crash can leave incomplete material, and a failed parent sync after publication is an unknown outcome: the entire published stage is retained for operator inspection, never automatically retried or cleaned up. Failures may require manual inspection if cleanup cannot finish. The [staging admission budget](snapshot-admission-budget.md) limits logical file bytes and stage count per root; it is not a filesystem quota or a free-space guarantee. No stage is automatically deleted and there is no inventory or cleanup endpoint. An operator sees usage and removes unused trees with the [maintenance commands](#usage-report-and-reclamation); deletion is not secure erasure. Stages may contain secrets and must remain protected. See [receiver details](project-snapshot-receiver.md).

## Usage report and reclamation

Two commands of the host agent (also in the standalone `dill-agent`) work
offline on the private state. Run them on the agent host as its user:

```sh
dill agent staging-report \
  --staging-root /private/stages --staging-catalog /private/catalog
dill agent staging-reclaim   # same flags
```

| Flag | Meaning |
| --- | --- |
| `--staging-root` | Required. |
| `--staging-catalog` | The catalog the writers use. Records of reclaimed trees are removed; omit it only for an uncatalogued root. |
| `--state-dir` | Optional, repeatable: a journal directory to read **in addition** to the registered ones. |
| `--no-journal` | For a root that no deployment journal has ever used, such as a `dill-serve` one. Refused when any journal is registered. |
| `--prepared-store` | The `--https-prepared-store` directory. Pass it whenever prepared updates have been enabled. |
| `--min-age` | Default `24h`, at least `1h`. Age is the newest modification time in the tree. |

### Journal registry

The staging root records which journals may reference its trees, in the private
file `.journals`. A combined agent adds its `--https-apply-state` as soon as it
opens or first creates the journal there, and at start when it has no deploy
grants but the journal exists, always before serving. `broker-local`
adds its `--history-dir` before it uses the root. Both commands open every
registered journal; a missing or unreadable one blocks reclamation. Broker
generation stores name no stage, so they are not registered.

**An agent or `broker-local` from before this change has registered nothing.**
Restart the agent on the new version before reclaiming, or name its journal with
`--state-dir`. A journal that is neither registered nor named protects nothing.
The prepared store is not registered: pass `--prepared-store` yourself.

If a registered journal is gone for good, for example because its directory
moved and the agent registered the new path, remove the stale entry:

```sh
dill agent staging-reclaim --staging-root /private/stages \
  --forget-journal /private/old-operations
```

This only forgets the entry; it reclaims nothing. It refuses while that
journal's file can still be read or its directory is in use. Forgetting a
journal whose deployments still run leaves their stages unprotected.

Do not downgrade while `.journals` exists: earlier agents treat it as
unaccountable and refuse uploads. Remove the file first; the next start on a
new version registers again.

Stop the agent (and any `broker-local` run) first. It holds its journal and
prepared store exclusively; both commands then report them as in use and remove
nothing. Both commands also take the receiver's admission lock, shared to report
and exclusive to reclaim, and read the references after taking it. A concurrent
upload, for example from `dill-serve`, receives **429** instead of running during
reclamation, and the command fails with `snapshot staging is busy` while an
upload is running. Nothing runs in the background.

### Report

Both commands print one JSON object (`version: "dill.agent-staging/1"`) with
`total`, `referenced`, `reclaimable` and `reclaimed` counts of trees, logical
bytes and inodes; `limitBytes`, `limitTrees` and `filesystemFreeBytes`; one
`trees` entry per directory with its `stageId`, `state` (`published`,
`incomplete` or `reclaiming`), size, `modifiedAt`, `references`, `reclaimable`
and, after removal, `reclaimed`; and `blocked` with any reasons nothing can be
reclaimed. The report changes no staged data.

Admission headroom is the two limits minus `total`. It does not reserve disk
space: keep `filesystemFreeBytes` above the admission headroom you need, plus
room for the journal and catalog.

### What is never reclaimed

| Reference | Source |
| --- | --- |
| `live-deployment` | The last successful deployment of each stack, used by later lifecycle and removal requests. |
| `unresolved-operation` | A journal row recorded as `pending` or `unknown`. It protects the stage it names and does not block other reclamation; a row whose stage cannot be read makes the journal invalid, which blocks. |
| `recovery` | A stage the journal still retains for another reason, such as partial effects. |
| `prepared-candidate` | A prepared candidate that has not expired. An expired one can never be applied. |

Broker deployments are covered through their journal rows. Trees younger than
`--min-age` are also kept, so an upload survives until it is first used.
Everything else is reclaimable, including uncatalogued and incomplete trees and
the stages of superseded or removed deployments. A client holding such a stage
ID, such as a review left for longer than the minimum age or a redeploy of an
older stage, must upload again.

Reclamation removes **nothing** and exits `1` when references are uncertain:

- a journal or the prepared store is missing, unsafe, corrupt, unsupported or in use;
- the registry is corrupt, or no journal is registered or named and
  `--no-journal` is missing;
- a referenced tree is missing from the root;
- an unexpired candidate belongs to a journal that was not named;
- the root holds an entry the receiver could not have written.

The journal cannot prove it is current. Never point these commands at a restored
or older copy.

### Interrupted reclamation

Each tree is first renamed to `.reclaim-<id>`, then its catalog record and
contents are removed, so a partly removed tree can never be deployed. After an
interruption or a crash, run `staging-reclaim` again: it finishes `reclaiming`
trees regardless of age. Until then they count against admission. No manual
repair is needed. Earlier agents treat a `.reclaim-` entry as unaccountable and
refuse uploads, so after an interrupted run, rerun reclaim to finish it before
an older agent can upload again.

## Release gate (#142)

| Requirement | Status |
| --- | --- |
| Enforceable admission limits; fail before publishing incomplete snapshots | Met: [admission budget](snapshot-admission-budget.md) and disk-pressure qualification. |
| Disk headroom | Limits are enforced and the report shows free space. Free space is not reserved; a full disk fails the upload before publication. |
| Read-only usage report | Met: `staging-report`. |
| Cleanup cannot collect live deployment, unresolved operation or recovery references, including concurrent admission | Met within the trust boundary above, provided every journal is registered or named. |
| Exhaustion and interruption on disposable state | Covered by tests in `internal/projectsnapshot` and `internal/agentcmd`. |

Application backup (#44) and journal coordination (#42) are separate; no journal
format changes. These commands have not been exercised on a deployed host.
