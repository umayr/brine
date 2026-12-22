# Webhook source and execution boundaries

This is an implementation and evidence matrix, **not a release verdict**. The
Dockerfile bundles Dill of Brine's own version with Pkl **0.31.1**. The earlier
v0.17.0 pair qualified managed Linux Docker, HTTPS SDK and the signed all-six-action
browser flow with published binaries and schema. The protected file-provider operator flow also produces matching signed HTTPS
notifications. Final whole integration review and Brine CI/merge remain release
work, not phased support.

## Incoming actions

| Source / actual execution target | Boundary | Evidence |
|---|---|---|
| Ordinary local Workspace / Docker or Podman | Plan, deploy, start, stop, restart use existing runner admission/locks. Workspace has no Git sync. Explicit engine/socket and matching declared engine required. | Local handler/runner component checks; Docker/Podman admission matrix below is **not** real-engine qualification. |
| Ordinary local root-level Git / local engine | Same actions plus source-only Git sync through existing pull/status path. Git source alone does not imply remote execution. | `webhook_git_test.go`; synthetic Git repository and runner component checks. |
| Local source needing deployment staging | Deploy records awaiting review and sends no operation; no unattended review is fabricated. | `TestDispatcherSupportsLocalActionsAndKeepsReviewBoundary`. |
| Duplicate delivery of an accepted trigger, before or after a restart; a failing notification destination | The same request is never executed twice: its operation is journaled once, and a second execution of it sends no deploy and is reported as unknown, not as a new result. A failed notification is retried by the sender alone; it neither changes the deployment's journaled outcome nor runs the deployment again, and a journal failure does not change the deploy. | `TestDuplicateTriggerDoesNotDeployTwiceAfterRestart`, `TestFailingDestinationDoesNotChangeOrRepeatADeployment`, `TestJournalFailureDoesNotChangeTheDeploy`. |
| Missing runner gates, unreadable state, secret/protected denial | No legacy incoming fallback. Source history without a source-protection check denies; a configured check must independently allow the source. | `webhook_dispatch.go: Validate`; denial tests. |
| Source bound to an old HTTPS target (a retained remote Git policy, disabled or not) | Never offered local incoming execution. The binding does not move the source to a local engine. | `TestDisabledRemoteGitNeverBecomesLocalWebhookGrant`. |
| Source with a recorded HTTPS request, resolved or not | Never offered local incoming execution. Inspection is not target handoff. The ledger cannot prove local authority, even if an operation was fenced without effects. No implicit handoff/record deletion is introduced. | `TestLocalWebhookNeverReclaimsInspectedRemoteSource`. |
| Trigger bound to an old HTTPS target (`remote_…` target ID) | Refused with `target_retired`: nothing runs or is sent. Settings → Webhooks shows it disabled with the reason and offers only Delete; enabling it is refused. | `TestRetiredTargetTriggersAreRefused`. |
| Workspace or Git / a paired host's agent (a stack whose target is a host) | The target is the host. **Plan** asks the host for a plan and saves nothing, so a review a person has open is left alone (it uploads the project and writes secret files, but changes no container); it is recorded in Activity. **Deploy** plans, applies that plan and waits for Dill's answer through the same path as the review page: the request is saved as `sending` before it is sent and never sent again, and variables, secret files and Git folder rules are the page's. A deploy may replace a review a person has open; that person's later confirmation then fails as "The review changed" and sends nothing. **Git sync** pulls the checkout, as for a local stack. Schedules are the same triggers with a time. **Stop** is offered when the host's agent lists it and is checked again when the trigger runs (`action_unavailable` if not); it plans and applies a stop of the whole stack, using the project when it can be read and the stack's labels when not. **Start** and **Restart** are offered and checked the same way, and like stop they run on a stack Brine did not deploy (they change no definition, but write its secret files first); they send the project, so a source that cannot be read or does not evaluate is refused rather than run by labels, and an engine mismatch holds them back as it does a deploy. A trigger for a stack on this machine runs plan, deploy, start, stop and restart through Brine's own agent when local stacks deploy that way, with the same rules; Git sync stays where it was. Down and teardown are never offered to triggers. Nothing is ever run on this machine instead, and a trigger for another target than the stack's is refused as `trigger_target_changed`. A run is refused and recorded, with no queue or retry, when an earlier request is still being driven by this Brine (`stack_busy`) or is unresolved (`unresolved_request`: an unknown outcome, or a request left sending or running by a restart, blocks until someone reads its status, fences or acknowledges it), when someone planned the stack between the trigger's plan and its send (`review_replaced`, nothing sent), when the files cannot be read (`source_unavailable`), or a stop would run without the project because they cannot be read or the host cannot evaluate them (`source_unavailable`, `project_does_not_evaluate`: a person sees that in a review, a trigger does not, so nothing is sent), when the stack's `config.engine` names another engine than the host reported (`engine_mismatch`, for plan and deploy only: stop is not held back, as locally), when the plan needs the take-over confirmation for a stack Brine did not deploy (`take_over_needs_review`), when the stack uses the secret broker or secret-enabled labels (`broker_stack`), when the host is not connected or cannot deploy (`host_unavailable`, `host_not_deployable`), when it is already taking two project uploads (`host_busy`: try again), or when Dill refuses (`plan_refused`, `target_declined`). Anything but a final Dill outcome is unknown. Git auto-deploy cannot be turned on for a host stack. There is no staging mode: the plan is the review. A deploy, start, stop or restart that the UI, the API or Git auto-deploy sends to the agent is journaled as an operation the same way (accepted and started when sent, one terminal event with Dill's outcome, unknown when Dill gave no final answer); a triggered one is journaled once. | `TestHostTriggerDeploysThroughTheReviewedPath`, `TestHostTriggerPlanChangesNothing`, `TestHostTriggerAndAReviewAPersonHasOpen`, `TestHostTriggerUnknownBlocksTheNextRun`, `TestHostTriggerBusyAndReplacedReviewsSendNothing`, `TestHostTriggerNeverTakesOverAStack`, `TestHostTriggerRefusesAnEngineMismatch`, `TestHostTriggerRefusesStartRestartAndStaleTargets`, `TestHostTriggerCanBeScheduled`, `TestHostTriggerStopFollowsTheHostsList`, `TestSignedRequestDeploysToAHost`, `TestHostApplyOfAReplacedReviewSaysSo`, `TestAPIDeployOnPairedHostIsJournaled`, `TestAPIDeployOnThisMachineIsJournaled`, `TestTriggeredDeployIsJournaledOnce`, `TestUnansweredDeployIsJournaledUnknown`, `TestApplyTellsTheJournalWhenItSendsAndHowItEnds`; on a real engine `TestPairedWebhookDeploys` (webhook deploy, Git sync then deploy, refusal while unresolved, Fence). |

`WebhookOptions` is discovery, not submission authority. Validation is repeated
under the actual operation's admission boundary. Unsupported/unavailable is not
an empty successful target response. Local socket identity is not physical
attestation; root/same-UID/mount topology remain trusted.

## Outgoing runtime observations

| Target | Boundary | Evidence |
|---|---|---|
| This machine / Docker or Podman | Sampled every five seconds. Connectivity, container state and health, stack health. An unreadable engine marks each observed container and stack unavailable. | `TestRuntimeSamplingPreservesReportedStateAndUnavailable`; synthetic engine. |
| A paired host's agent | Read about once a minute; the same events and limits, under the target `host_<id>`. Stack association needs the stack to deploy to that host. An unreadable host is one connectivity change and keeps what was last seen; a revoked host is not read. See [Paired hosts](webhooks.md#paired-hosts). | `TestPairedHostHealthChangeSendsOneEvent`, `TestPairedHostStackRules`, `TestPairedHostDisconnectAndReconnect`, `TestRevokedHostIsNotReadOrReported`, `TestSlowHostDoesNotBlockOthersAndIsReadOnce`, `TestHostWatcherReportsNoHostOfflineJustAfterStarting`; real agent connection with a synthetic engine, **not** a real host or engine. |

## Outgoing transport qualification

`TestRealHTTPSDeliveryPreservesUnknownAndHistory` is an opt-in disposable Linux
check using production service initialization and sender workers against a generated
TLS receiver on a private, non-loopback interface. Default trust rejects the
untrusted certificate before HTTP; fixture-only trust then permits HMAC-verified
delivery and explicit redelivery through the unchanged destination policy. Three
attempts and stable delivery identity persist, the reported operation remains
unknown, and receiver response bodies are not retained. It needs neither an engine
socket nor published host ports. This is transport evidence, not a substitute for
producer/catalog and operator qualification.

## Restore and uncertainty

- Source Restore is a separate authenticated browser-only, private local archive
  operation for eligible Workspace sources. No Git checkout overwrite, remote
  fallback, deployment from a receipt, push, variables, secret stores or runtime
  data restoration. Real CLI/Chrome qualification verifies checkpoint, retained
  previous files, a new restored revision, offline exact archive lineage and
  unchanged engine state; it does not qualify protected remote execution.
- Protected local source: a real CLI/browser fixture provisions monotonic
  protection metadata offline with the production writer, then proves history
  controls unavailable, authenticated checkpoint review denied, and webhook
  options exclude it while still including an eligible sibling. Source bytes,
  zero retained revisions, unchanged runtime and zero lifecycle records are
  checked. After shutdown, loss of the protection-state root refuses real CLI
  startup without recreating it. This is denial/recovery-boundary evidence,
  **not** a secret-deployment setup or protected execution qualification.
- Lost successful HTTPS stop response: real target stopped, Brine records unknown,
  holds the binding and never replays. Exact target inspection advances verified
  lineage; a separate browser acknowledgement resolves the queue while preserving
  its reported unknown outcome. A new request may then execute.
- Engine start outage after replacement: this tested pair reports **unknown /
  unknown**, while observed runtime has lost the original and cleaned failed
  replacement. Inspection leaves recovery unresolved. A held valid deployment
  review is denied by recovery admission. Do not call this a reported
  failed/partial receipt or infer success/failure from the observed damage.
- `TestIncomingWorkerHardCrashDoesNotReplay` kills an actual queue worker process
  after durable `running` plus readiness sent after marker sync/close. Both
  reopened workers complete fresh independent-binding probes, while the crashed
  request keeps stable unknown/duplicate identity/binding block and never repeats. This is a
  **queue-component** crash check, not a whole Brine/target/browser crash test.

## Engine evidence limits

Real new paired managed execution has been qualified on a dedicated **native
Linux Docker** daemon only. The underlying named managed contract is not a claim
of Podman support. `TestLocalEngineAdmissionMatrixIsNotRuntimeQualification`
checks both local engine selections with a synthetic runner; it must not be cited
as a Podman runtime pass. Ordinary Dill Docker and Podman integration CI passed on the exact reviewed and
merged protocol source. That does not qualify the named managed protocol on
Podman. Broader provider/engine combinations are not qualified by this webhook
work. The supported file-provider operator boundary above is qualified; final
review and required Brine CI/merge checks remain release gates.

Current real-pair harness inputs and exact commands are retained in the delivery
record. Native opt-in tests skip without explicit disposable runtime variables;
a native `make test` pass alone does not establish real-engine/browser evidence.
