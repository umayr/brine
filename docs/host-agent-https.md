# Direct HTTPS host agent (experimental, read-only by default)

Run one agent per Docker target. The standard `dill` binary includes `dill agent`, which accepts the same arguments as the standalone `dill-agent` shown below. This mode is an alternative to the private Unix agent listener. The default HTTPS routes serve only session, inventory, inspect, logs and capability metadata. Staging, preview, deployment, removal, manifest and operation status require host-local opt-ins, explicit operation grants and a separate deploy bearer. Environment reveal is not available over HTTPS. Docker still uses an explicitly enrolled local Unix socket. Treat log and inspection output as potentially sensitive.

1. As the service account, run `dill-agent init-https --dir /absolute/new/credentials` under a trusted parent. This creates an owner-only directory with a TLS certificate/key, session signing seed, and unique bearer credential. Existing directories are never changed. If creation is interrupted, inspect the partial directory rather than reusing it blindly.
2. Start the agent with `--https-dir /absolute/new/credentials --https-listen <private-ip>:<port>` and the normal `--engine-socket`, `--engine-id`, `--daemon-id` and `--generation` enrollment flags. Supply a literal private address; apply host firewall rules for your network and keep the credential directory and all ancestors protected. Do not run a public listener or forward the Docker socket.
3. From a private local terminal, invoke the same command with `--print-https-pairing` appended. This prints one JSON bundle to stdout and exits without listening; **the output is a reusable secret**, not an expiring code. Copy it only through trusted local means, with the listener address entered separately in Brine. Do not log, paste into public support messages, or store the bundle in ordinary temporary files. The export records the configured engine binding; the signed session checks the actual daemon before Brine accepts it. The exact v1 bundle remains monitor-only, including when deployment is configured. The deploy credential is never part of this export.

## Capability metadata

`GET /v1/capabilities` requires the monitor bearer over HTTPS and returns `schema: dill.agent.capabilities.v1`, a `monitor` operation-name array and a separate `deployment_grants` array. Deployment entries require both an active configured backend and an explicit host grant; disabled backends are never advertised. Entries are metadata, not authorization: this route does not enable staging, invoke an engine, expose credentials, or let a monitor bearer use deployment routes. A deploy bearer cannot read the monitor document. The report describes configured routes, not successful workload execution or independent daemon capabilities. No endpoint is probed by executing an operation.

## Separate deployment authority

Provision an independent random 32-byte deploy credential out of band. Never repurpose a current or retired monitor token as a deploy token. Store it as unpadded base64url (optionally followed by one newline) in an owner-only regular file under trusted ancestors. Pass its absolute path with `--https-deploy-token-file`. Staging and deployment startup configurations require this file and reject a credential equal to the monitor token. `init-https` does not create it. Grant each operation with a separate `--https-deploy-grant NAME`; the default is no grants, and unknown names are rejected. A grant does not enable or replace the corresponding backend configuration or its checks.

| Credential | Grant | HTTPS method and route |
| --- | --- | --- |
| Monitor | built-in monitor | `POST /v1/session`, `/v1/inventory`, `/v1/inspect`, `/v1/logs`; `GET /v1/capabilities` |
| Deploy | `stage` | `POST /v1/snapshots` |
| Deploy | `manifest` | `GET /v1/snapshots/{id}` |
| Deploy | `preview` | `POST /v1/deploy/preview` |
| Deploy | `apply` | `POST /v1/deploy/apply` |
| Deploy | `journal-apply` | `POST /v1/deploy/journal-apply` |
| Deploy | `checked-apply` | `POST /v1/deploy/checked-apply` (journal-bound exact-predecessor update only) |
| Deploy | `remove-preview` | `POST /v1/deploy/remove-preview` |
| Deploy | `remove` | `POST /v1/deploy/remove` |
| Deploy | `start-preview`, `stop-preview`, `restart-preview` (separate grants) | `POST /v1/deploy/{action}-preview` |
| Deploy | `start`, `stop`, `restart` (separate grants) | `POST /v1/deploy/{action}` |
| Deploy | `journal` | `GET /v1/deploy/journal` (read-only current opaque journal ID) |
| Deploy | `status` | `GET /v1/deploy/operations/{requestId}` |
| Deploy | `fence` | `POST /v1/deploy/fence` |
| Deploy | `secrets` | `POST /v1/secrets/write`, `/v1/secrets/remove`, `/v1/secrets/requirements`, `/v1/secrets/status` ([secret files](#secret-files)) |

Clients send exactly one `Authorization: Bearer` header using the designated credential. Neither credential falls back to the other. In particular, status does not grant manifest access, fencing or any other operation. These names configure a local policy; there is no new bundle or session format. A client that sends the old monitor bearer for deployment requests cannot deploy through this listener.

At the HTTPS authorization boundary:

- `401 Unauthorized`: TLS or a single valid bearer is missing (including wrong or revoked credentials).
- `403 Forbidden` with a plain-text `forbidden` body: the bearer is valid but lacks authority for this configured route. Do not retry with a different credential or escalate. This is distinct from the existing signed monitor protocol's structured stale-epoch error.
- `404 Not Found` after authentication: the method/path is not exposed or its backend is unavailable. An authorized backend can separately return `404` for missing data; this never proves absence of deployment effects.

## Optional catalogued staging

Both `--https-staging-root` and `--https-staging-catalog` must point to distinct existing private roots. With the deploy credential configured, `--https-deploy-grant stage` enables uploads and `--https-deploy-grant manifest` independently enables lookup. Without the staging flags the routes are unavailable. Staging can store sensitive files, so enable it only when the Brine instance and roots are trusted. It uses the bounded [snapshot staging protocol](snapshot-staging.md) but does not expose `dill-serve` health/status. An ambiguous upload is not safe to retry automatically. Staging alone never evaluates the project, writes to Docker, or deploys it. The [staging admission budget](snapshot-admission-budget.md) limits logical file bytes and stage count per root, but does not guarantee physical free space or automatically remove stages; see [usage report and reclamation](snapshot-staging.md#usage-report-and-reclamation).

## Optional deployment preview (native Linux Docker)

With the combined `dill agent` entrypoint, supply `--https-preview-state` (the same private coordination directory used by the qualified CLI) and `--https-preview-pkl` (an absolute operator-managed Pkl executable), in addition to the staging configuration and `--https-deploy-grant preview`. Only enable this for **trusted projects and a trusted Brine instance**: preview evaluates Pkl with the agent account's privileges. This is not a sandbox. Do not expose deployment preview from a network where the bearer credential is not adequately protected.

Authenticated `POST /v1/deploy/preview` accepts exactly `stageId`, `manifestSha256` (the catalog's lowercase hex digest) and `stack`. The agent revalidates the published tree and runs its own binary's `dill preflight up` with the configured engine socket and daemon ID, shared coordination state, no-prune and already-present images (`pull never`). Client-supplied command, paths and overrides are not accepted. The successful response is the existing `dill.preflight/1` result. This preview may write coordination metadata but does not mutate Docker. It is not an approval. When checked deployment is enabled and permitted by the recorded ownership, the response advertises `X-Dill-Deployment-Mode: create` or `update`.

### Staged project confinement

Every Pkl evaluation the agent starts for a staged project, for preview, apply, requirements and the broker operations, runs with `--root-dir` set to that snapshot and with `--omit-project-settings`. A project can import and read files inside its own snapshot and use `package:` dependencies. It cannot read or import anything else on the host, including the agent's credentials, and a symlink does not get around this. A `PklProject` cannot change these limits or start an external reader; its other evaluator settings are ignored too. `env:` reads still see the [operator env files](#operator-env-files-for-pkl-env-reads). This limits file access, not what a deployment may do, so the trust rule above still applies.

## Agent digest key

Previews, broker requirements and broker reviews return digests that cover evaluated configuration, environment values included: `inputDigest`, `selectionDigest` (which covers the live containers), the broker `configDigest` and the `config_hash` entries of a broker review plan. The agent computes them as HMAC-SHA256 under its own key, so someone who receives them, such as Brine, cannot test guesses for a value against them. They keep the same form and clients only store them and send them back. The `dill.config-hash` container label is not keyed.

On the first start with deployment preview enabled the agent writes 32 random bytes to `agent-digest.key` in the `--https-preview-state` directory and reuses them afterwards. The file must be a regular file (not a symlink or hard link) owned by the agent's user with mode 0600; anything else stops the agent from starting. The key is never returned or logged. The agent passes it only to its own `dill` subprocesses, which remove it from their environment before evaluating Pkl.

To rotate it, delete that file only and restart the agent. Open previews, prepared candidates and broker reviews become stale and are refused; review them again. Journal entries and status stay readable, and no container changes. The same applies once when upgrading from an agent that returned unkeyed digests. The `dill` CLI and `dill broker-local` do not use the key, so do not compare their digests with the agent's.

## Operator env files for Pkl `env:` reads

Imported Compose stacks read their values with `read("env:NAME")` or `read?("env:NAME")`. The agent runs Dill with a clean environment, so give it dotenv files that it adds to that environment. Only agent flags choose a file; a staged project, Brine or any request cannot.

- `--https-env-file PATH` is the default file for every stack.
- `--https-stack-env-file STACK=PATH` (repeatable) is the file for one stack. It **replaces** the default for that stack; the two are never merged. Repeating a stack, an invalid stack name, or a relative or unclean path stops the agent from starting. Both flags require deployment preview.

Each file must be an absolute clean path to a regular file (not a symlink) owned by the agent's user with no group or other permission bits, at most 1 MiB with values of at most 64 KiB. The agent checks it at startup and again, reading it fresh, for every operation that evaluates the stack: preview, apply, lifecycle actions, removal, prepared capture and broker requirements/apply. A stack with no file behaves as before.

The format is dotenv, read by the same parser as `dill --env-file`: `KEY=VALUE` lines, `#` comments, one pair of surrounding quotes stripped, and a repeated key keeps its first value. Keys must match `[A-Za-z_][A-Za-z0-9_]*`. A file that sets `DILL_*`, `PATH`, `HOME`, `LANG`, `LC_*`, `XDG_*`, `LD_*`, `DYLD_*` or `PKL_*` is rejected whole, with the key named at startup. Multi-line values do not fit this format; use file secrets for them, not env.

An unreadable or invalid file fails the operation before any engine contact. The HTTPS client sees only the fixed message `operator environment file unavailable` (409 on previews) or the status error `ENV_FILE_UNAVAILABLE`; paths, keys and values are never returned or logged. A variable the file does not define and the Pkl does not default fails evaluation, so preview fails and nothing changes.

Isolation is per file. A host-wide `--https-env-file` lets every stack's Pkl read every value in it, so put per-stack secrets in `--https-stack-env-file` files. Values reach containers (as with Compose) but not the HTTPS API: previews and statuses carry resource names, actions and digests, never environment values. The input and selection digests do cover the values, so changing a file after a preview makes the reviewed digest stale and the apply is refused, and a changed value plans a recreate. The returned digests are keyed with the [agent digest key](#agent-digest-key). See [config hash policy](config-hash-policy.md) for what each digest covers.

### Per-stack env files and secrets

A stack's secrets go in its own `--https-stack-env-file`, referenced from Pkl as `read("env:NAME")`; the Pkl source and Brine hold only names.

- **Isolation.** A stack with its own file reads that file and nothing from the shared or any other stack's file, so a name that exists only in another stack's file is a missing variable: evaluation fails before any engine call. `--https-env-file` is shared by every stack without its own file and is for non-secret settings only; the agent logs a warning at start when it is set together with `--https-stack-env-file`.
- **Rotation.** Files are read fresh for every operation, so no agent restart or rotation token is needed. A changed value changes the service's config hash and the next deploy plans a recreate; an unchanged value is a no-op. Dill does not watch the files or deploy by itself.
- **Visible through inspect.** Values are delivered in the container environment. Anyone with access to the engine can read them with inspect, as with Compose and Portainer. For file delivery use the [broker contract](broker-secrets.md).
- **Ownership of the files.** Whatever renders them (for example an Infisical agent template) owns their content, updates and removal. It must leave each one a regular file (not a symlink), owned by the agent's user, with no group or other permissions. Dill writes no files for env delivery, so it has nothing to clean up.
- **Redaction.** `plan`, `diff` and `config` print `[redacted]` for every env value (`config --show-env` prints them locally), and agent previews, statuses and operation results carry no values or Pkl output. One limit remains: a local Pkl type error from the `dill` CLI can quote the offending value.

Not supported: typed secret references, provider plug-ins, or Dill or the agent talking to a secret service. `read("env:NAME")` with a host file is the only environment provider.

## Optional checked deployment, removal and status

Configure `--https-apply-state /absolute/private/operations` on the combined agent to make the journal-backed routes available for explicit grants. It must be a separate existing owner-only directory, with trusted stable ancestors. Keep it, the staging roots, and the shared CLI coordination state durable. Never remove or recreate state to clear an uncertain outcome. One agent process owns the history directory. The journal retains every request ID and result. It compacts superseded snapshot references and resource IDs without dropping live ownership, removal tombstones or unresolved intent. Existing compatible histories upgrade in place; do not downgrade or replace the upgraded journal with an older copy. At 90% of the 16 MiB journal limit, deployment responses advertise `X-Dill-Journal-Capacity: low`; admission and fencing fail closed with HTTP 507 when space is exhausted. Existing status remains readable. Keep disk headroom for the atomic replacement and do not delete history to make room. The earlier experimental create-only history did not record exact ownership and cannot be used with this format; it is not an adoption path.

`POST /v1/deploy/apply` accepts the exact preview's `stageId`, `manifestSha256`, `stack`, and `selectionDigest`, a 32-character lowercase hexadecimal `requestId`, and `confirm: "create"` or `"update"` as advertised by the preview. The agent checks the snapshot and preview, saves intent, and runs checked `dill operation up` with the same coordination state as cooperating CLI callers. Creation requires all selected resources to be absent. An update requires exact recorded immutable container and network IDs. It may add containers but cannot omit managed containers or attach existing volumes (Docker volume names can be reused). No operation falls back to the legacy executor or adopts resources.

### Managed lifecycle (new paired protocol; not in 0.11.0)

`POST /v1/deploy/checked-apply` requires a separate `checked-apply` grant, the exact journal header, and the standard apply fields plus `priorRequestId`. Only `confirm: "update"` is valid. The canonical prior request must differ from the new request and match the current managed head; existing history reservation atomically compares that same head again after preview. A changed predecessor or duplicate request never executes and never falls back to create or the unbound/ordinary apply routes. This is a source-owner fence, not a new approval mechanism.

Qualified update previews also include `X-Dill-Prior-Request`, identifying the exact managed predecessor inspected by the preview. This is planning evidence, not a submission fence or automatic approval; consumers must preserve their source/review gates.

`GET /v1/deploy/journal` requires its own `journal` deployment grant and an empty body. It returns only `{"journalId":"..."}` with the same exact `X-Dill-Journal-Id`; it never exposes rows, source, credentials or execution authority. A monitor session cannot discover it. Callers must still match the reviewed deployment predecessor; discovering a journal is not ownership proof.

On the qualified native Linux Docker backend, each lifecycle preview accepts only `stack`, with the exact current `X-Dill-Journal-Id`. It uses the last successful managed deployment's retained stage and immutable network/container ownership. An unowned, removed, or uncertain stack is rejected, never adopted. Its response includes the action-specific named preflight, `X-Dill-Prior-Request`, and `X-Dill-Deployment-Mode: start|stop|restart`.

The corresponding action endpoint accepts `stack`, `selectionDigest`, a fresh `requestId`, `priorRequestId`, and `confirm` equal to that action, with the same journal header. It rechecks the selection, source and predecessor; persists pending intent before the existing coordinated `_managed-operation` child; and records terminal facts without retrying an uncertain child. No source override or automatic review approval is supported. Status replies for these requests include `action`; a genuinely reported successful no-op retains `effects: none`, not `complete`. Crashed pending requests remain unknown and block further mutation. These routes do not establish a qualified Podman agent contract.

For the private managed-child runtime check, run on Linux with pinned Pkl 0.31.1, the newly built binary, a cached `docker.io/library/busybox:1.36` image, and an explicitly disposable Docker Unix endpoint:

```sh
export DILL_PKL_PATH=/absolute/path/to/pkl-0.31.1
export DILL_BINARY="$PWD/bin/dill" DILL_TEST_ENGINE=docker
export DOCKER_HOST=unix:///absolute/path/to/disposable-docker.sock
make build
make integration-test DILL_TEST_RUN='^TestDillRealEngineManagedLifecycle$'
```

The check uses the Docker API rather than requiring a separate Docker CLI, asserts retained immutable IDs across stop/stop/start/restart, and cleans only creation-receipt IDs with an independent bounded cleanup context. It skips on macOS; a skip is not Linux execution evidence. The consumer's opt-in `TestHTTPSRealManagedLifecycle` separately qualifies staging, journal creation, signed HTTPS lifecycle, monitor denial, actual pinned-container state, fence results and duplicate denial on this contract.

`POST /v1/deploy/remove-preview` accepts `stack`, uses the last successfully deployed stage, and returns a qualified `down` preview plus `X-Dill-Prior-Request`. `POST /v1/deploy/remove` accepts `stack`, `selectionDigest`, a new `requestId`, `priorRequestId` from that header, and `confirm: "remove"`. Removal only stops and deletes the matched containers. It retains volumes, the network, images, and snapshots. A removed stack is recorded, not silently recreated or adopted. The deploy bearer can submit only explicitly granted operations; a deploy credential is not itself an attended or Git approval.

`GET /v1/deploy/operations/{requestId}` observes a request without submitting it. A known result contains the request ID, stack, state, effects, and when available a validated Dill operation ID. A `failed` result may also carry `errors`, a list of at most eight `{code, message}` entries copied from the operation result: `code` is an upper-case identifier of at most 64 bytes and `message` is Dill's own fixed text of at most 200 bytes (letters, digits, spaces and `. , ; : ( ) ' - _` only; a message that does not fit that rule is replaced by an empty string and its code kept). They never carry engine, evaluator, file, environment or path data, and the operation's stderr is not forwarded. `errors` is stored with the journal row, so a later lookup of the same request ID returns it; the field is absent on every other state and on failures recorded before it existed. A client that decodes the status strictly must accept the optional `errors` field (Brine does from the release that includes umayr/brine#307). A disconnect after durable admission does not request cancellation. Pending at process restart is `unknown`, never replayed; unknown or partial effects block further writes for that stack. `404` or a delivery failure does not prove absence of effects. Use [local recovery inspection](agent-journal-recovery.md) to check what the stopped agent's original journal recorded for one request. There is no automatic acknowledgement, retry, deletion or rollback. Direct engine access or an uncoordinated CLI is outside the cooperative locking guarantee.

### Fence a request that was never admitted

For recoverable submissions, capture `X-Dill-Journal-Id` from the managed preview, then send the same header on `POST /v1/deploy/journal-apply` (same body as apply), status lookups, and fencing. The journal-bound apply route rejects absent or mismatched IDs. Keep the ID with the pending request. A new journal gets a different ID; never restore an older copy of a live journal as a way to recover a write.

An authorized client may explicitly `POST /v1/deploy/fence` with the original journal header and exactly `requestId`, `stack`, and `confirm: "fence-if-unadmitted"`. If the request already exists, Dill returns its status without changing it. Otherwise Dill durably records `state: "not-admitted", effects: "none"` before responding. The same request ID can never subsequently be admitted, including an apply that already entered preflight. Fencing never cancels or rolls back an admitted operation. A missing status, failed fence, or mismatched journal is not proof that no write occurred. Each fence consumes a small permanent journal record.

### Coded refusal before admission

`POST /v1/deploy/apply`, `/v1/deploy/journal-apply`, `/v1/deploy/checked-apply`, `/v1/deploy/remove`, `/v1/deploy/start`, `/v1/deploy/stop` and `/v1/deploy/restart` may refuse a request with HTTP `409` and `Content-Type: application/json`:

```json
{"refused":{"code":"STALE_REVIEW","message":"the reviewed selection no longer matches the target","effects":"none"}}
```

The body is returned only where the refusal happens strictly before the request ID is durably reserved in the journal and before any engine mutation. Guarantee: nothing was admitted or reserved for that request ID and nothing was started. (A concurrent explicit fence can still write its own `not-admitted` row for that ID.) Retry requires a fresh review and a new request ID; never resubmit the old review. `effects` is always `"none"` and `message` is fixed text per code.

| Code | Meaning |
| --- | --- |
| `STALE_REVIEW` | The reviewed selection digest or managed ownership no longer matches what Dill evaluates now, or (checked-apply, remove) `priorRequestId` is no longer the stack's current request. |
| `REVIEW_UNAVAILABLE` | The review could not be reproduced (evaluation or stage verification failed) before admission. |
| `NOT_ELIGIBLE` | The stack's recorded mode does not allow this apply or remove (apply, journal-apply, checked-apply and remove only). |

The absence of a `refused` body means unknown, not "not admitted". Every other non-200 reply is unchanged and carries no code, including `deployment busy` (the slot may be held by an earlier attempt of the same request ID, so it proves nothing), `request already recorded`, `broker deployment required`, `deployment journal does not match`, `request could not be fenced`, any failure after reservation was attempted (a failed journal save may already have published the pending row), `507` and `503`. Clients must treat those as an unknown outcome and look up the request ID. Old clients ignore the body and keep treating `409` as unknown, which stays safe. New codes may be added; treat an unrecognized code as unknown.

## Secret files

`--secrets-dir` (or `DILL_SECRETS_DIR`, default `/run/dill/secrets`) names the directory of target secret files. The agent passes it to every Dill process that evaluates a stack. The `secrets` grant needs the same backends as `preview`, and is listed in `deployment_grants` when enabled; the capabilities document has no other field for it.

Every route takes `Content-Type: application/json` and only the deploy bearer. A body has exactly the listed fields.

| Route | Body | Success |
| --- | --- | --- |
| `POST /v1/secrets/write` | `stack`, `name`, `uid`, `gid` (numbers), `mode` (`"0400"` or `"0440"`), `value` (base64, 1 to 65536 decoded bytes); at most 96 KiB | `{"status":"written"}` |
| `POST /v1/secrets/remove` | `stack`, `name` | `{"status":"removed"}` or `{"status":"absent"}` |
| `POST /v1/secrets/requirements` | `stack`, `stageId`, `manifestSha256` | the JSON of `dill secrets requirements` for the verified staged snapshot |
| `POST /v1/secrets/status` | `stack`, `secrets`: up to 256 objects with exactly `name`, `uid`, `gid` and `mode`, names unique | `{"contract":"dill.secrets/1","secrets":[{"name","uid","gid","mode","managed","status"}]}`, in request order: `status` is `present`, or why the file cannot be used ([reasons](secrets.md#a-valid-file)). No paths, no values |

A refusal is `{"error":...}`: `409` `external` (a file Dill did not write is never overwritten or removed), `400` `invalid_request`, or `503` `unavailable`. Values are not logged, journaled or returned.

Remote preview and deployment failures do not name the secret at fault. Ask `/v1/secrets/status` after one, with the grants from `/v1/secrets/requirements`; keep them to ask after a start or restart, which stages nothing. It evaluates no project and reads the files at the time of the request, so it can differ from what the failed attempt saw.

### Running under systemd

The packaged [unit](../packaging/systemd/dill-agent.service) runs as `dillagent` and cannot write under `/run`. When you enable the `secrets` grant, also install [dill-agent-secrets.conf](../packaging/systemd/dill-agent-secrets.conf) as a drop-in; see [the install guide](host-agent-systemd.md#secret-files-drop-in). It creates `/run/dill/secrets`, which is the same host path the Docker daemon reads, keeps it across restarts, and lets the agent write and check files owned by any user.

Without the capabilities the agent can handle only secrets whose `uid` and `gid` are its own: a grant for another user, including the default `0`, is `unavailable` on write, and another user's 0400 file is `unreadable` at deploy time.

The capabilities are `CAP_CHOWN`, `CAP_FOWNER` and `CAP_DAC_READ_SEARCH`. They serve Dill's own file checks and writes, and the engine. Child processes inherit them, including Pkl, but [evaluation of a staged project is confined to its snapshot](#staged-project-confinement), so a project cannot use them to read host files. The agent also refuses to start with the `secrets` grant unless a deploying grant (`apply`, `journal-apply`, `checked-apply` or `candidate-apply`) is enabled.

### Upgrade Brine first

Brine releases older than the one that bundles this support cannot read the capabilities of an agent that enables **every** grant including `secrets`: they accept at most 32 entries. Upgrade Brine before enabling the grant.

## Credential lifecycle

TLS uses an independently shared SHA-256 pin of the leaf certificate. The signed monitor protocol still uses its own persistent signing key. To invalidate a bearer, replace its token file through an authorized host operation and restart; the other token is unaffected. Removing the target from Brine alone does not invalidate a copied monitor bearer. Re-pair monitor clients separately. Deploy credential replacement does not rotate the journal, add an authority generation to confirmations, or establish that an existing pending request may safely resume. The generated certificate is valid for five years; renewing it changes the pin and requires re-pairing. Protect the daemon socket separately; the agent's network credentials are not Docker credentials.
