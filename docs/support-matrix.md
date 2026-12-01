# Execution and recovery support matrix

This is an index of current boundaries, not a claim of new runtime qualification.
The container defaults to Dill **0.13.1** and Pkl **0.31.1**. Remote agents are
provisioned and versioned separately; capabilities and target identity still
need verification. See [current state](CURRENT-STATE.md) for recorded evidence.

## Supported paths and owners

| Path | Execution / scope | Admission and recovery |
|---|---|---|
| Ordinary local Workspace | Dill subprocess; explicit Docker or Podman endpoint | Source check, protected-state/downgrade gates and operation-specific coordination. Plan is a point-in-time diff, not a saved executable approval. |
| Ordinary local Git | Same local execution; Git source does not imply a remote target | Same admission as Workspace. Pull/push are source operations. Local auto-deploy is paused. |
| Paired HTTPS target | Read-only by default; checked managed writes require explicit target-local opt-in and custody | Reviewed source, target capabilities/identity, ownership and request recovery. Inspect the original request after an unknown outcome; never automatically replay. Docker-scoped qualification, not remote Podman support. |
| SSH target | Separate enrollment/read path | Identity pins, dedicated credentials and transport restrictions. Not an alternate deployment transport; real-SSH qualification remains outstanding. |
| Central secret broker | Separately provisioned providers and reviewed delivery | Native broker admission and recovery, not the retired strict-secret runner. Provider/engine qualification is scoped; see the broker guide. |
| Local snapshot staging | Explicit local Unix socket and immutable-file review | Transfers source only. Does not deploy, authorize later execution or sandbox project evaluation. Unknown transfer requires inspection before retry. |
| Signed incoming automation | Only explicitly eligible sources/actions | Revalidates current source/target/grants at admission. A manual preview is not an unattended grant. See the webhook matrix. |

- [HTTPS target and recovery](remote-agent-https.md)
- [SSH enrollment](target-registry.md) and [separate environment reveal](remote-reveal.md)
- [Broker setup](broker-secrets.md) and [qualification](broker-runtime-qualification.md)
- [Incoming/outgoing webhook support and evidence](webhooks-support.md)

Brine owns workspaces, Git, authentication, operator consent and display. Dill
owns configuration semantics, plans, engine operations and target-side outcomes.
Container/image inventory and explicitly allowed administrative actions retain
their existing engine boundary. They are not a fallback for managed execution.

## Recovery is not one interchangeable feature

| Record / action | Authority | Does not establish |
|---|---|---|
| Source revision / local Restore | Brine source archive | Runtime rollback, volume/database recovery, variables or secret-store restoration; no implicit deploy or Git push. |
| Deployment request outcome | Dill target evidence, interpreted under the relevant client contract | Success from an HTTP disconnect, local log message or apparently running container. |
| Notification delivery | Brine webhook delivery record | A different execution outcome. Delivery failure does not mean deployment failure. |

See [source Restore](source-history.md). Keep these records linked by their
existing identities rather than introducing another competing execution journal.

## Retired paths

Alpha, strict-secret options, Alpha coordination and operation-history options
are rejected at startup. Direct strict runner/controller entrypoints are
rejection-only compatibility boundaries. They cannot plan, discover, apply,
activate a binding or fall through to ordinary execution.

Existing protection state is still opened and validated. Removing disabled
startup wiring does not remove protected-state classification, unknown-history
checks or downgrade denials. Never delete or recreate protected state to enable
ordinary deployment. Missing/unreadable required state remains a denial.

The remaining internal strict parser/process/admission helpers are retained for
existing regression fixtures, not as a supported execution API. Removing those
fixtures requires a separate dependency review; do not reactivate a historical
contract merely to make an old test run.

## Unfinished infrastructure is not a supported feature

The optional metrics-history lifecycle has no production writable opener or
mounted history accessor at this revision. Signed metrics building blocks do
not themselves constitute collection, charts, alerts or a history route.
Prometheus exposition and optional Brine history are separate requirements.
Do not infer either from the existence of a codec or SQLite store.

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
