# Implementation and backlog reconciliation

Baselines: Brine `24305291e3458fe46d8d6fa16352aac5047c2e84`, Dill `ee3810814ae90481e4faa47ffcc195b7a9f810bd`. Brine bundles local Dill **0.13.1** and Pkl **0.31.1**; remote agents are separately provisioned. The remote deployment guide currently references **0.13.0**. This review did not upgrade an agent or establish released-pair equivalence.

## Results and decisions

- **Remote management exists:** paired HTTPS reads, reviewed deployment, durable request inspection and opt-in Git automation are not new backlog items. The bounded integration here makes host links target-specific for accessible navigation, labels enrollment state independently of live availability, links back to the dashboard, and explicitly distinguishes local dashboard counts from fleet inventory.
- **Fleet acceptance remains scoped:** new tests exercise the authenticated production HTTP handler with three synthetic logical targets: unavailable, verified empty and populated. They verify selected-host routing, no fallback, no eager inventory reads on the registry index, and continued access to other targets after one fails. A 320px, JavaScript-disabled browser flow checks keyboard selection and honest outage/empty presentation. This is not three real agents, real TLS/enrollment, deployment or engine qualification.
- **Restore stays source-only:** the operator selected source-only Restore and keeping the archived-deployment seam disabled. No provider archive route, credential/grant lifecycle, deployment-from-receipt or runtime/data rollback was enabled. See the [archive decision](archive-restore-integration.md).
- **UI work is acceptance reconciliation, not wholesale rebuilding:** all 24 handoff issues are mapped in the [UI acceptance matrix](ui-acceptance-reconciliation.md). Existing screens are acknowledged; broad unchecked requirements are not inferred complete from screen existence.
- **Independent cross-repository triage:** the [core backlog matrix](backlog-reconciliation.md) accounts for 11 Brine core issues and all 32 open Dill issues in the supplied snapshots. Together with the UI matrix, this covers 67 open issues. The lead corrected inaccurate first-pass mappings, checked issue sets/titles mechanically, and supplemented storage, metrics and coordination findings with current Dill source/documentation.

No GitHub issue, release asset, deployment, live service or companion Dill source was changed. The matrices recommend actions; they do not close issues or certify every acceptance criterion.

## Recommended issue actions

1. **Brine #9:** update the issue to acknowledge shipped HTTPS inventory/deployment and Git automation. Keep broader fleet acceptance open. Do not describe SSH or remote Podman as qualified by the HTTPS Docker path.
2. **Brine #11 / UI #37–#38:** reconcile the existing incoming/outgoing Webhooks screen and its tests; separate remaining schedules/backup work rather than build duplicate destination screens.
3. **UI #19–#42:** update each handoff with shipped behavior, unmet contract-dependent requirements and actual executed evidence. Appearance and ordinary inventory screens are not absent; catalog/source management, schedules and general audit are separate gaps. Screen-reader acceptance remains unverified.
4. **Dill #31 / #141:** prioritize acceptance review of structured lifecycle failures and monitor/deploy credential separation as implemented close-candidates, not automatic closures.
5. **Dill #142:** distinguish shipped bounded staging admission from outstanding physical-capacity/maintenance/reclamation work. **Dill #150 / Brine #185:** distinguish existing metrics building blocks from a mounted, qualified producer/history feature.

## Verification

- Final `make build test vet`: passed, exit 0.
- Final `npm run test:ui`: passed, exit 0 — 25 component tests, one Playwright-configuration test and 222 browser tests passed; three opt-in browser tests skipped (credential mutation, production broker notification and real paired remote webhook fixtures were not supplied).
- Final combined check ran in the isolated integration worktree. These are local verification results, not a claim that released-agent qualification ran.
- Issue coverage check: passed — exact Brine core and Dill issue sets, no duplicate rows, and all 24 UI issue IDs/titles match the snapshots.
- Independent economy review: no actionable defect reported in the selected final code/docs; this was source review, not runtime qualification.
- An initial full browser run found the added dashboard link displaced the existing Back to inventory keyboard path. The link was moved after existing navigation; the final full browser rerun passed, including the existing inspection keyboard flow and the new fleet test.

### Outstanding qualification and owners

| Status | Owner | Next action |
|---|---|---|
| Not run: released-agent three-target lifecycle, credential rotation/revocation, outage/restart and cooperating CLI locks | Brine/Dill integration lead | Provision independently verified disposable Linux Docker targets with separate monitor/deployment custody; run the pinned-pair lifecycle and failure/recovery cases. Synthetic handler tests do not replace this gate. |
| Not run: real SSH transport/enrollment | Transport qualification owner | Verify SSH user, agent and engine identity and run isolated read/revocation tests; no deployment fallback. |
| Not implemented here: aggregate fleet observations on the dashboard | Brine operator UI owner | Scope a bounded capability-aware read-only summary, explicit observation freshness and outage display; do not merge remote data into local counts. |
| Intentionally disabled: archived-project deployment seam | Brine/Dill contract owners | No activation under the confirmed source-only Restore scope. A separately requested archived-deployment feature needs its own custody/status/approval contract and qualification. |
| Not run: screen-reader verification | UI acceptance owner | Exercise affected controls with assistive technology and attach evidence to the relevant handoff issues. |
