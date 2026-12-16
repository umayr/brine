# Brine and Dill: current state and roadmap

Brine owns workspaces and operator workflows. Dill owns the schema, engine operations and target-side results. Start with the [execution and recovery support matrix](support-matrix.md) for current boundaries; see the [roadmap](../ROADMAP.md) for proposed work.

## Shipped / present

- **Local control plane:** Brine provides stack editing and lifecycle through a local Dill subprocess, engine inventory and some direct container/image mutations, Git-backed stacks, non-secret variables, invite-only members with server-enforced stack roles and scoped API keys, signed webhooks, daily scheduled operations and opt-in snapshots of Brine's own state with a Settings → Backup page. The image defaults to Dill v0.23.0 for local execution; remote agents are versioned separately. Remote writes require separately provisioned deployment custody and explicit host grants; monitor pairing never supplies them. Variables are not secret storage. See [README](../README.md), [runner](../internal/dill/runner.go), and [server startup](../cmd/brine/main.go).
- **Central secret broker:** operator-provisioned Vault KV v2, Infisical and allowlisted file acquisition feeds reviewed Dill delivery through Variables, native Plan and shared History. Unknown results reconcile the original request without replay; retirement is separately reviewed and no-prune. This does not enable retired Alpha execution or ordinary secret deployment. See [broker setup](broker-secrets.md) and [scoped qualification](broker-runtime-qualification.md).
- **Standalone Dill:** ordinary stack operations, operation/coordination interfaces and ordinary no-prune paths remain available under their guards; current Dill also has experimental local `dill-serve` health/status and opt-in snapshot staging, separate from the default build. Staging is not deployment or secret delivery. See Dill's [disabled-entrypoints status](https://github.com/umayr/dill/blob/v0.23.0/docs/disabled-alpha-secrets.md) and [service contract](https://github.com/umayr/dill/blob/v0.23.0/docs/dill-serve.md).
- **Direct HTTPS remote deployment:** Brine pairs a private, pinned Docker target; Dill defaults to read-only. With host-local write opt-in, Brine can review and stage exact project files, preview and confirm create/update/removal, and look up a durable request outcome. Writes require recorded ownership; removal retains data and does not adopt untracked resources. Opt-in Git automation is Brine-owned. A verified fence can stop a never-admitted request from arriving late, but cannot cancel an admitted operation. See [Brine's remote deployment guide](remote-agent-https.md) and the [Dill agent guide](https://github.com/umayr/dill/blob/v0.23.0/docs/host-agent-https.md).
- **Other opt-in paths:** Brine also supports local snapshot staging to `dill-serve`. It does not enable HTTPS deployment.

## Disabled, not merely unfinished

- Brine has no local Alpha execution profile, qualified-operation client, operation-history store or strict-secret workflow. Their startup options (`--profile`, `--coordination-*`, `--operation-state-dir`, `--secret-*`) are gone, so passing one stops startup with an unknown-flag error. Brine does not read or delete state an older build left in those directories. Existing secret state and downgrade/unknown-history guards remain: **do not delete or bypass them**. See [startup](../cmd/brine/main.go), [secret gate](../cmd/brine/secret_gate.go), and its [denial tests](../cmd/brine/secret_gate_test.go).
- The bundled Dill v0.23.0 has no Alpha disposable-volume or strict file-secret entrypoints (removed in Dill #229); secret declarations fail closed and secret-history protections remain. Historical paired Alpha tests and releases are not evidence that these functions work at this revision. Ordinary operations must not bypass those protections.
- **Dill bump checklist:** after changing `DILL_VERSION`, refresh the vendored goldens with `make dill-goldens DILL=<dill-checkout>` and run the [released-pair checks](dill-integration-tests.md#refresh-on-a-dill-bump).

## Removed

- **SSH enrollment and environment reveal:** the SSH transport, SSH enrollment, the SSH fields of the target registry, remote environment reveal, its audit and signing and the reveal review page are gone. HTTPS pairing is the only remote path; reveal returns only if Dill adds it over HTTPS. `--remote-forward-dir`, `--remote-reveal-enabled`, `--remote-reveal-seed-path` and `--remote-reveal-audit-dir` stop startup with a message saying so. Old registry and reveal-audit files are left on disk untouched. An old SSH registry entry is shown as unsupported, read-only and without actions, and stays in the file until an operator removes it; Brine never rewrites its content. Snapshots no longer include the reveal audit directory or seed.

## Evidence and unqualified paths

- **HTTPS deployment:** Disposable Linux arm64 Docker on Colima covered reviewed lifecycle, Git deployment, late-request rejection, post-admission restart without replay, and capacity refusal ([lifecycle evidence](https://github.com/umayr/dill/pull/108#issuecomment-6970362755), [recovery and retention evidence](https://github.com/umayr/dill/pull/110#issuecomment-6997931833)). Those checks are not a production rollout or a qualification of remote Podman or local Alpha. Use a supervised disposable-host pilot before relying on automation.
- **Remote reads:** independently verify the pairing's agent and engine identity. Engine sockets are privileged trust boundaries, not a sandbox. Podman is not supported by that agent CLI.
- **Project transfer:** staging moves potentially sensitive project files, not an approved execution. Dill's receiver has stricter path rules than Brine's builder; compatibility and explicit whole-file-list consent matter. Trusted local filesystem, same-user and retention assumptions apply; hashes alone do not authenticate a sender. See Dill's [receiver limitations](https://github.com/umayr/dill/blob/v0.23.0/docs/project-snapshot-receiver.md) and Brine's [sender](../internal/projectstaging/sender.go).

## Planned / dependencies

1. Keep Dill the execution and coordination authority and Brine the operator interface and workspace owner. Broader managed execution still requires negotiated contracts and matching endpoint identity; successful inventory alone does not establish ownership.
2. Run a supervised disposable-host pilot with the released agent before broader adoption. Staging alone grants no execution authority and does not sandbox source evaluation.
3. Later work includes more visible recovery and diagnostics, staged coexistence with existing controllers, source-aware recipes, backup schedules and persistent metrics history. Dependencies and acceptance criteria are tracked in [open issues](https://github.com/umayr/brine/issues); phase labels are not claims of implementation.

## Evidence limits

This document summarizes checked-in source and documentation at the revisions above; it does not establish deployed versions, release-artifact equivalence, production safety, or live service behavior. Historical evidence is deliberately scoped to its recorded revisions and test environments. Consult source and rerun relevant isolated integration tests before relying on a capability; neither a passing unit test nor a protocol type alone proves qualification.
