# Run an offline Procedure revision

`scripts/run-offline-procedure.py` is a standalone, opt-in operator tool. It runs one reviewed UTF-8 JavaScript ES module (at most 256 KiB) and reports success or failure for its SHA-256 revision. Brine does not receive or evaluate the module. There is no HTTP endpoint, schedule, package installation, API token, network access or SDK client in this runner. Use it for offline checks with non-sensitive inputs embedded in the reviewed module, not for deploys or secret handling.

Use Python 3 on Linux or macOS, a Docker CLI, and an explicitly selected **dedicated** Linux Docker daemon with the default seccomp profile and working CPU/memory/PID controls. A context name alone does not prove any of these properties. Verify the endpoint before use. Provision the runtime image once on that daemon:

```sh
docker --context "$PROCEDURE_CONTEXT" pull node@sha256:c20202e30389495313c0525dea9595a486ff2b09dda6bdf40bf95706e2498a54
```

Review the module, record its digest in your trusted revision record, and pass that **previously approved** value when invoking it. Hashing unreviewed source immediately before executing it does not constitute approval. The runner hashes and passes the same bytes to Node; subsequent changes require a new digest.

```sh
python3 scripts/run-offline-procedure.py --context "$PROCEDURE_CONTEXT" \
  --sha256 "$APPROVED_REVISION" ./check.mjs
```

The guest uses a numeric non-root UID, no added capabilities, no privilege elevation, a read-only root filesystem, no host mounts or engine socket, a disabled network and bounded resources. It receives the module on standard input. No caller environment variables are passed to the guest. Standard output and error from the module are discarded; use the process exit status, not printed text, for check results. A zero exit and confirmed exited container state are required. A 15-second client deadline terminates a stuck run while the supervising process and daemon remain available. Cleanup targets only the exact returned container ID.

**Failure handling:** A lost daemon connection or killed supervisor is not a clean cancellation. Inspect the dedicated daemon for `brine-procedure-…` containers and reconcile ownership before cleanup or retry; an unconfirmed outcome is not success. Do not use a production/shared daemon for externally supplied or hostile code. Container boundaries share the daemon host kernel. Without a journal, the runner does not retain history or prevent replay. Neither mode automatically recovers abandoned containers, authorizes Brine members, issues API credentials, or dispatches scheduled Procedures.

## Journalled invocations

Choose a stable private directory on a trusted local filesystem, owned by the operator (mode 0700). Initialize once; initialization refuses to overwrite an existing journal. Use the same directory for every invocation you want serialized. Use non-secret IDs: they appear in history. The stable ID for a scheduled slot must not change on retry.

```sh
mkdir -m 700 "$JOURNAL"
python3 scripts/procedure_journal.py "$JOURNAL" init
python3 scripts/run-offline-procedure.py --context "$PROCEDURE_CONTEXT" \
  --sha256 "$APPROVED_REVISION" --journal "$JOURNAL" --run-id "$RUN_ID" ./check.mjs
python3 scripts/procedure_journal.py "$JOURNAL" history
```

The runner reserves the run ID, digest, runtime image, context and unique container name before contacting Docker. A journal admits one run at a time across revisions. Success requires confirmed exit and cleanup; an observed unsuccessful guest exit is recorded as failed after cleanup. Exceptions or interrupted supervision are not success. History is read-only and can display a stale `running` row after a crash; the next writer obtains the exclusive lock and marks that row `unknown`. An unresolved row blocks new execution. Inspect the exact recorded context and container, verify it is no longer executing, and reconcile any effects **before** running `python3 scripts/procedure_journal.py "$JOURNAL" acknowledge-unknown "$RUN_ID"`. This preserves the row as `inspected_unknown`; it does not change the outcome to success, stop a container, or permit reusing that ID. Never clear a blocker by deleting or switching journals. IDs remain reserved after success and failure as well.

The 10,000-record limit fails closed. There is no automatic pruning, quotas across separate journals, protection against deletion/restoration of the journal, or distributed locking. Back up an idle journal as trusted operator state; restoring an earlier copy loses newer idempotency evidence. Guest output, module source, and credentials are not stored.

To qualify locally against the dedicated engine, set `BRINE_PROCEDURE_TEST_CONTEXT` to its name and run `python3 scripts/test-offline-procedure.py -v`. Verify all four tests actually run rather than skip. Tests cover the guest restrictions, digest mismatch, nonzero module exit and deadline failure.
