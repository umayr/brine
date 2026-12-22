# Execution and recovery support matrix

This is an index of current boundaries, not a claim of new runtime qualification.
The container holds Dill of Brine's own version and Pkl **0.31.1**. Remote agents are
provisioned and versioned separately; capabilities and target identity still
need verification. See [current state](CURRENT-STATE.md) for recorded evidence.

## Supported paths and owners

| Path | Execution / scope | Admission and recovery |
|---|---|---|
| Ordinary local Workspace | Brine's own agent: Dill's `host` package in Brine's process, on a local Unix Docker or Podman socket. If it does not start, or the engine address is not a Unix socket, local stacks cannot deploy and Brine says why; nothing falls back to the `dill` program | Every action is planned, reviewed and sent once, as for a paired host, with Dill's plan digest; refusals and unknown outcomes are shown as reported. At start, stacks the agent refuses or handles differently are listed with their fix (docs/hosts.md). |
| Ordinary local Git | Same local execution; Git source does not imply a remote target | Same admission as Workspace. Pull/push are source operations. Local and host stacks auto-deploy through their agent (docs/hosts.md). |
| Paired host stacks | Dill through the host's own agent (docs/hosts.md); nothing runs on this machine for them | Delete removes only Brine's record, after a fresh read of the host shows none of the stack's containers, nothing unresolved and the host connected; otherwise it refuses. When the host is unpaired, refused or not connected, **Forget this stack** (API: `{"forget": true, "confirm": "<stack>"}` in the delete body) deletes only Brine's record: containers, volumes and files there stay. A request with no final answer blocks it until the host is revoked. Start and restart of a managed container go through the reviewed path for its service. A pull may take one-time registry credentials for that host. |
| Old HTTPS targets | Not loaded or sent anything; listed on Hosts for re-pairing with the agent | Brine does not start while an HTTPS request has no verified outcome; resolve it with Brine v0.15.0. See [old HTTPS targets](hosts.md#old-https-targets). |
| Managed secrets | Vault KV v2 and Infisical references written as Dill secret files | Rootful engines only. The secret broker was removed; see [migrating off the broker](broker-migration.md). |
| Local snapshot staging | Explicit local Unix socket and immutable-file review | Transfers source only. Does not deploy, authorize later execution or sandbox project evaluation. Unknown transfer requires inspection before retry. |
| Signed incoming automation | Only explicitly eligible sources/actions | Revalidates current source/target/grants at admission. A manual preview is not an unattended grant. See the webhook matrix. |

- [Old HTTPS targets](hosts.md#old-https-targets)
- [Managed secrets](secrets.md) and [migrating off the broker](broker-migration.md)
- [Incoming/outgoing webhook support and evidence](webhooks-support.md)

Brine owns workspaces, Git, authentication, operator consent and display. Dill
owns configuration semantics, plans, engine operations and target-side outcomes.
Container/image inventory and explicitly allowed administrative actions retain
their existing engine boundary. They are not a fallback for managed execution.

## Recovery is not one interchangeable feature

| Record / action | Authority | Does not establish |
|---|---|---|
| Source revision / local Restore | Brine source archive | Runtime rollback, volume/database recovery, variables or secret-store restoration; no implicit deploy or Git push. |
| Deploy rollback and Recover (agent with Dill v0.30.0 or later) | Dill on the stack's host; [hosts.md](hosts.md#rollback-and-recovery) | Data, volume or database recovery; an unknown outcome is not a completed rollback. |
| Deployment request outcome | Dill target evidence, interpreted under the relevant client contract | Success from an HTTP disconnect, local log message or apparently running container. |
| Notification delivery | Brine webhook delivery record | A different execution outcome. Delivery failure does not mean deployment failure. |

See [source Restore](source-history.md). Keep these records linked by their
existing identities rather than introducing another competing execution journal.

## Retired paths

Local Alpha execution, qualified coordination, operation history and strict-secret
execution have been removed, along with their startup options. Passing one of
those options stops startup with an unknown-flag error. The retired
secret-binding API still answers with a denial and changes nothing.

Existing protection state is still opened and validated. Removing the retired
paths does not remove protected-state classification, unknown-history
checks or downgrade denials. Never delete or recreate protected state to enable
ordinary deployment. Missing/unreadable required state remains a denial.

## Unfinished infrastructure is not a supported feature

Metrics history (`--metrics-history-enabled`, see the README) records host
CPU, memory, disk and load once a minute for the host pages' charts. There are
no alerts and no automatic retention: samples are deleted only when an owner
clears them by hand, from Settings or `/api/metrics-history/clear`. Prometheus
exposition is a separate requirement.

For maintenance, complete a bounded operator workflow before adding another
protocol surface. Reuse current contracts and records; preserve denials and
unknown outcomes when removing obsolete implementation. New transports must
not introduce different definitions of ownership or successful execution.

## Retirement-cleanup verification

Against Brine baseline `176938c`, with no Dill contract or bundled-version change:

- `make build test vet`: passed before and after cleanup.
- Focused retired-entrypoint and ordinary-action admission tests: passed.
  These cover nil dependencies, no child launch, unchanged private state,
  callback rejection and source/protection admission order.
- `npm run test:ui`: 25 component tests, one Playwright configuration test
  and 221 browser tests passed; three browser tests skipped because their
  opt-in fixtures were not supplied (credential mutation, production broker
  notification, real paired remote webhook).
- Browser fixtures were local and synthetic. This is not renewed real-engine,
  provider or released-agent qualification. No live target was changed.
- A scoped cheap reviewer examined the proposed transformations against the
  original baseline and found no concrete regression. The worker tool could
  not review the isolated final branch; final diff inspection and execution
  were performed by the lead.
