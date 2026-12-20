# Local process quarantine

Releases before Brine's own agent ran local stacks through the `dill` program. Before starting each command they saved an intent for its stack, and a command whose end was never confirmed left that intent behind. Unknown means its effects may have happened; never replay to find out.

Brine no longer starts `dill` processes and writes no new intents. It still reads the ones an old `dill` process left before the upgrade. **For one more release**, a stack named by such an intent is refused on every local path: the stack page's Plan and Apply, the API, webhooks, schedules, Git auto-deploy, the startup secret rewrite and source saves. Stop and down are refused too. An error reading the intents refuses the same way; it is never taken for no intent. The page says "a process quarantine record that the dill program left before the upgrade names this stack", and the log names which path was refused.

## Operator recovery

Recovery is **reboot-only**. Eventual process exit does not clear an intent. A Brine/container restart is not an execution-host reboot. No PID-based or operator-attestation-only override exists.

On the original execution host, using the original private data root, list intents:

```sh
brine --data-dir /absolute/original/data --process-quarantine=list
```

The JSON maps deployment IDs to exact intent tokens. IDs are `deployment-` plus the first 32 hex characters of SHA-256 of the stack name. Retain the matching token, inspect target effects, and arrange an execution-host reboot through your normal maintenance procedure. Brine does not reboot the host for you. Then explicitly clear that intent:

```sh
brine --data-dir /absolute/original/data --process-quarantine=recover \
  --quarantine-stack STACK --quarantine-token EXACT_SAVED_TOKEN \
  --quarantine-inspected --quarantine-same-host
```

Both confirmations are mandatory. Recovery is offline: it refuses while a Brine holds the data directory (`the data folder is in use by another Brine (pid …)`). The command checks boot-session change and exact-token identity; stale tokens cannot clear successor intents. Clearance is not a successful deployment result and does not run or replay any operation. These local operator commands use filesystem ownership/permissions, never start the HTTP server or engine, and never initialize missing quarantine state.

Do not copy, relocate, roll back or replace the data root to recover. Boot evidence assumes the original execution host; the same-host flag is an operator confirmation, not machine attestation. Missing, malformed or insecure state requires investigation, not deletion/reinitialization. Destruction of the entire trusted root and all initialization anchors is outside the loss-detection guarantee.
