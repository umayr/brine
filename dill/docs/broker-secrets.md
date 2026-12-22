# Broker-delivered static secrets

This contract was published in Dill v0.12.0 and Brine v0.5.0. Brine has since removed its secret broker ([migration](../../docs/broker-migration.md)) and Dill its host agent, which served this contract over HTTPS and as `dill broker-local`. The commands below remain, but nothing in this repository calls them. Provider authentication and resolution belong to the caller, never Dill. This is separate from the removed Alpha secret execution; never use ordinary execution as fallback.

## Boundaries and profile

`broker-requirements --contract dill.broker-secrets/1 -f /absolute/captured/compose.pkl -p stack` discovers value-free logical names, per-service file grants, and canonical evaluated-config digest from trusted captured Pkl. It is not sandboxing, target qualification, resolution, approval, or mutation. Verify and retain the complete source capture and target enrollment independently.

`dill.broker-profile/1` is a private operator file (canonical no-symlink path, regular private 0400/0600, namespace UID0-owned, at most 64 KiB). It admits exactly one Docker or Podman qualification and rejects unknown/duplicate fields, ambiguous engines, cross-engine layouts and invalid maps.

`broker-profile-info --contract dill.broker-profile/1 --broker-profile /absolute/private/profile.json` is an offline exception: exports engine/target/endpoint commitments and `runtimeOutcome:not-run`; it needs neither runtime store nor engine and proves no health. Non-init broker commands may use `--broker-profile` instead of `--engine-socket` and `--coordination-daemon-id`, never both.

## Commands and recovery

`broker-init`, `broker-prepare`, `broker-preflight`, `broker-managed-operation`, and `broker-retirement-prepare` require `--contract dill.broker-secrets/1 --broker-store /absolute/private/store`. Init explicitly provisions; missing used state is never recreated. Non-init additionally needs trusted source, coordination and profile-or-legacy target inputs. In legacy Docker mode these include `-f`, `-p`, `--engine-socket`, `--coordination-daemon-id`, `--coordination-state-dir`, and `--source-digest`; profile mode replaces only socket/daemon selection. Prepare accepts bounded private stdin; review accepts scope/handle metadata; managed execution also needs selectionDigest and native ownership expectation. It rechecks capture and ownership under target lease, activates before mutation, then uses captured DAG and journal. Values never appear in replies.

The commands above that perform operations require the runtime store; `broker-requirements` and `broker-profile-info` do not.

Reviewed retirement uses `dill.broker-retirement/1`, exact predecessor references and an authenticated separately MAC-bound empty generation. It preserves prior generations, volumes and provider values. Exact empty evaluated config and full current stack coverage are required; omitted/duplicate workloads fail review and guardrails. No prune: omitted secret users block retirement and must be resolved through retained-source mount removal or separately reviewed lifecycle. Preparation alone does not mutate; normal review and managed execution follow. A lost or uncertain response is unknown, never permission to replay. Retain resources on unknown outcomes.

## Ownership and limits

Linux private generations are immutable per-service, read-only, target-checked for owner/mode, and length-framed HMAC authenticated; prepared generations expire after five minutes. Activate durably before engine mutation and retain active material on uncertainty; no automatic deletion. Namespace profiles require mapped grant owners, namespace UID0 private-root ownership, and executor/engine matching user AND mount namespaces and identical root view. No automatic namespace entry, privilege helper, host-root remapping or non-Linux fallback.

Stable runtime paths are canonical no-symlink descendants of the authenticated private generation root; type, mode, single-link ownership and mapped IDs are checked against namespace/root snapshot before and after observation. Only default no-child-remapping container namespace is admitted; custom maps and unknown evidence are denied. Podman uses explicit private IPC. Broker markers alone never authorize adoption; authenticated active generation and exact read-only mounts are required.
