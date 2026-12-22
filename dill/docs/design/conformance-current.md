# Current-feature conformance and deferred acceptance

Evidence for the current `dill.pkl` API. The Docker and Podman integration jobs both run `make integration-test`, which is the whole `test/integration` package, so an assertion there is the same code on both engines. CI runs Docker and Podman 4.9; nothing here is a claim about Podman 5 or about a particular host.

## Preflight failures change nothing

`TestConformancePreflightFailuresMutateNothing` runs one table against a real engine. Each case adds one fault to a pending change that would recreate a service, remove an orphan (`--prune`), pull a new image and create a volume and a network. It runs `up`, and `up --dry-run` where the dry run reaches the check, and requires the diagnostic and an identical engine inventory afterwards: container IDs, states, start times and labels, and every network, volume and image. A control then runs `validate`, `plan`, `diff` and `up --dry-run` on the same change without a fault, requires the same inventory, applies it and requires the inventory to differ.

| Class | Cases |
|---|---|
| Evaluation and schema | Pkl syntax, wrong type, unknown property, missing `read("env:…")` variable |
| Semantic validation | cycle (full, selected and `--no-deps`), missing dependency, reserved label, `healthy` edge on a disabled health check, undeclared hook job, unknown selection |
| Ownership and name conflicts | foreign container, managed volume and managed network; missing external volume and network |
| Jobs (#24) | manual prerequisite without a success, hook job still running |
| Image checks | `healthy` edge on an image without `HEALTHCHECK`, locked image not prepared |
| Privilege (#41) | `privileged`, `pidMode = "host"`, a dangerous `capAdd` without `--allow-privileged` |
| Protected storage (#39, #41) | no schema yet: a protection property on a volume is rejected |
| Unsupported on Podman | devices, `networkMode = "bridge"`, unpublished port, `local` log driver, logging `maxFile`, two network attachments (before Podman 5) |

The job and image checks run after `pullPolicy = "always"` pulls, because they need the image, so such a failure can leave newly pulled images. The `HEALTHCHECK` check also runs after `missing` pulls of every changing service. `--dry-run` does not run them.

Unit tests with a recording fake engine cover the same ordering without an engine: `TestConformanceUpFailureBeforeMutation`, `TestConformanceCapabilityDiscoveryAndSelection`, `TestRunUpConfigPreflight`, `TestRunUpConfigOwnershipBeforePullAndCreate` and `TestMissingEnvVariableFailsBeforeEngine`.

### Container spec probes

A full or selected `up` probes each service it will create or recreate before it stops, removes or creates anything, so a create-time failure leaves running services alone; see [lifecycle failures](../lifecycle-failures.md#up-fails-before-it-disrupts). `probe_test.go` covers a missing bind source, a failed pull and leftover probes on both engines, and requires the same inventory after a refused `up`.

### Not preflighted

A probe is never started, so these fail while Dill is already changing the engine. The stack network may have been created, and **on recreate the old container has already been removed, so that service stays down**. Containers the failed run created are removed; that does not restore the old one.

| Failure | Status |
|---|---|
| Host port in use, host device or path permissions, kernel limits, a command that cannot start, a service that never becomes ready | Only a start finds these. |
| Missing host device on Docker | Docker resolves devices only at start. Pinned by `TestConformanceBadDevicePath`. Podman has no device mappings and refuses them before anything changes. |
| Missing named volume that its driver cannot create | A probe creates no named volume, so only `up` finds this. |

## Target checks and what is deferred

Target preflight (#40) is partial:

- Ordinary `up` checks ownership, external volumes and networks, image metadata and job outcomes, then probes each changing container spec. It does not repeat the other checks immediately before each disruptive action.
- Checked operations compare a reviewed selection again before the first write; see [named preflight](../named-preflight-v1.md). Local Docker only.
- Dill does not look at bind sources on the client's filesystem: the engine may be on another host. `TestUpLeavesBindSourcesToTheEngine` covers this.
- Artifact preparation is separate only when asked for: `dill pull`, or [digest preparation](../private-image-preparation.md), then `up --pull never`. Ordinary `up` pulls per `pullPolicy`, `missing` by default.
- Readiness is checked after start, never predicted.
- The `host` package plans an `up` with PASS/FAIL/UNKNOWN checks of published host ports and bind sources, and `Apply` runs them again under the locks and declines a FAIL before it changes anything. A recipe that needs what the engine lacks is still refused at plan, with the limits listed by ID in `Error.Checks`. See "Checks" in the `host` package documentation. `TestHostApplyChecks` covers this on both engines.
- The `host` package can run an `up` from recorded image IDs, never pulling, and keeps replaced images by tags of its own when asked. See "Running recorded images" in its documentation; `TestHostApplyRecordedImages` covers it on both engines. An image ID is local to one engine. With Docker's containerd image store, a single-platform container's image ID was seen to be its image's ID, and an image rebuilt locally under the same tag is gone before Dill can keep it, which the container's result says. Multi-platform images on that store have not been verified.
- A service's snapshot block has the `host` package run a save in a container before an up changes its image; see "Saving data before an update" in its documentation. It saves only: restoring is by hand, expiry only marks, and Dill removes no saved data. `dill up` refuses such a replacement without `--skip-snapshots`. `TestHostApplySnapshot` and `TestHostApplySnapshotKilled` cover it on both engines. A block may name a host command instead, run by the embedding program through `host.Options.Snapshots`; `TestHostApplyHostSnapshot` covers it with a fake runner. Restore, and restore on rollback, are not implemented.
- Not implemented: checks in the CLI and `dill operation` (which reports `OPERATION_FAILED` for a missing capability, and whose `validate` and `plan` do not check adapter capabilities); an operator policy for unknowns; permission, size and mount-identity checks.

## Fixtures

| #18 fixture | Current evidence | Limit |
|---|---|---|
| VPN with namespace consumers | `TestNetworkOwnerRealEngine` (shared namespace, owner replacement, refused partial update), `TestDillUnchangedStackIsIdempotent` | |
| Sized tmpfs | `TestDillProcessFields` reads size, mode and flags from `/proc/mounts` | |
| TV worker with entrypoint and host-gateway | `TestServiceEntrypointOverride`, `TestDillUnchangedStackIsIdempotent` (both on one service), `TestDillProcessFields` (`/etc/hosts`) | `host-gateway` can be unavailable on Podman host or none networking |
| Completed database job | `TestManualJobOutcomeGatesConsumer`, `completed` edges, lifecycle hook tests | Checked operations refuse stacks with jobs (#42) |
| Dashboard with secret refs | Secret-sentinel tests for command output, logs, previews and operation results | Secret references are #10; ordinary deploy rejects file secrets |
| Protected storage | Rejected, see above | #39, #41 |
| Privileged monitoring denied by policy | Rejected without `--allow-privileged`, see above | Operator policy is #41 |

## Other shared evidence

| Area | Evidence | Limit |
|---|---|---|
| Ownership and failure | `TestDillForeignContainerOwnership`, `TestDillRealEngineFailedStartCleanup` | Cleanup is not restoration of replaced containers or application data |
| Cancellation | `TestDillCancelledUpRollsBack`, `TestDillCancelledCommands` | No durable outcomes or cross-process locking (#42) |
| Partial and no-op | `TestDillPartialUpKeepsOtherServices`, `TestDillOwnedContainerReconciles`, `TestDillUnchangedStackIsIdempotent` | |
| Stale reviewed selection | `TestAlphaQualified…` tests (`PREFLIGHT_MISMATCH`), Docker only | Qualified coordination is not offered on Podman |
| Redaction | `TestSensitiveEnvironmentRenderedConformance` and the sentinel tests | Plan-diff redaction is a key-name heuristic. `config --show-env` prints plaintext values, and engine inspection exposes them |

## Skips

A skip is logged with its reason and is not a pass.

| Skip | Engine | Reason |
|---|---|---|
| Podman-only preflight cases | Docker | Docker supports the request |
| Two network attachments rejection | Podman 5+ | Supported there |
| `stale-reviewed-selection` | both | Needs qualified coordination; see the Docker-only row above |
| `cpuset` | Podman CI | The rootless runner has no `cpuset` cgroup controller |
| Unpublished port, logging `maxFile` and `compress`, second network attachment in the unchanged-stack test | Podman | Unsupported, or one attachment before Podman 5 |
| `TestAlphaQualified…` coordination and managed-lifecycle tests | Podman | Docker-only profiles |

## Golden contracts

`testdata/golden/manifest.json` lists the machine outputs consumers decode. Each fixture is produced and compared by a Dill test, and `TestManifest` fails on a fixture holding a planted `SENTINEL` secret. Brine vendors every set for the Dill release it bundles and runs its decoders against them (umayr/brine#330).

## Deferred

Secret references (#10); checked job execution (#42); target preflight and unknowns (#40); protected storage and mount identity (#39, #41); operator policy (#41); durable unknown outcomes and locking (#42); approved and stale prepared plans (#43); versioned semantic IR and protocol (#38, #19). Existing legacy volume reuse and orphan deletion are not a migration guarantee for future protected bindings or deletion policy.
