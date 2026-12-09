# Local Procedure invocation contract (v1)

The external runner can offer one previously approved module revision over one Unix socket. It loads and hashes the source **once at startup**. Changing a source file cannot change the running grant. Stop the listener to withdraw future access; an admitted run can finish. The runner's operator controls the module, expected digest, runtime image, dedicated context and journal, not the socket client.

After [initializing a journal](offline-procedures.md), create a separate private socket directory (`0700`) on a trusted local filesystem. Run:

```sh
python3 scripts/serve-offline-procedure.py --socket "$SOCKET_DIR/procedure.sock" \
  --module ./reviewed.mjs --sha256 "$APPROVED_REVISION" \
  --context "$PROCEDURE_CONTEXT" --journal "$JOURNAL"
```

Only give socket access to an authorized caller. Access is a capability to invoke **this one revision**, not authentication of a Brine user. Keep the journal, engine socket, host paths, module store and runner credentials outside the caller's sandbox. Do not forward this socket over TCP. The grant has no per-user quota; mutually untrusted local users sharing the same UID/host filesystem are not isolated by file modes.

One newline-terminated JSON object (at most 1024 bytes) per connection. Required fields: `version: 1`, `op: "run" | "status"`, lowercase 64-hex `revision` and `id`. A new `run` also requires `expires`, a UTC Unix timestamp in seconds no more than 60 seconds ahead. This is the **admission** deadline, not a guaranteed completion time. `internal/procedure.Client` uses a stable hash of schedule identity and local slot, independent of revision. The service verifies revision, rejects extra/duplicate fields, checks the deadline immediately before reservation and journals before contacting Docker. Duplicate matching IDs return the existing outcome rather than re-executing, except that all run requests received while a run worker is busy are rejected without admission. There is no run queue. Status only reads the receipt and can run concurrently with execution. The listener handles at most four connections at a time; incomplete frames time out, and excess connections are closed without admitting a run. The response contains only `version` and `state`; no guest output. A disconnected client or malformed response means unknown, not safe to submit a new ID. Reconcile using the original ID and grant. During pre-reservation input, status for the in-flight slot reports `unknown` until there is a durable receipt. `absent` describes a point-in-time lookup, not proof of non-execution: an original request may still be in transit, or a journal may have been lost or rolled back.

If the listener was terminated abruptly, inspect journal history and the named guest; reconcile as described in the journal instructions. The service refuses to replace an existing socket. Verify no process owns a stale socket before removing that socket. Start a new grant to load another revision. No guest API credential is issued.

## Scheduling from Brine

Enable durable webhook state and configure Brine with `--procedure-socket "$SOCKET_DIR/procedure.sock" --procedure-revision "$APPROVED_REVISION"`. One local grant is supported. In the owner’s Webhooks settings choose **Offline Procedure** with the expected digest, select the daily time, named zone and expiry, then review the permission. This action cannot receive signed HTTP requests. Removing the grant prevents future admissions; already admitted work may finish.

Request history records the slot outcome and the runner ID as its operation ID. `completed` describes the dispatch; check the outcome (`succeeded` or `failed`). If the acknowledgement is missing, inspect that ID in the runner journal before releasing a manager block. Releasing a manager block does not resolve an unknown journal entry. Neither side replays the slot. Changing the configured socket path or digest invalidates the old binding; never reassign an existing socket path to a different trust domain. No member-issued execution grant, guest SDK access or backfill is implied.

The scheduled Procedure fixture requires `BRINE_PROCEDURE_TEST_CONTEXT=colima-paired-fc-docker` and `BRINE_PROCEDURE_TEST_DAEMON_ID` set to the independently verified disposable daemon ID. The harness refuses an unexpected local socket or daemon before starting a runner. These are test prerequisites, not production Procedure settings.
