# Config hash policy

For contributors. The `dill.config-hash` container label is how Dill decides a running container no longer matches its service. It is a contract with running stacks. There is no hash version field or migration.

## What it covers

`config.ServiceConfigHash` ([`internal/config/hash.go`](../internal/config/hash.go)) is the unkeyed SHA-256 of one JSON payload of the normalized service:

- service and container name, image as written (not its digest), restart, environment, command, entrypoint, user, process and runtime settings;
- each mount with its **resolved** source (bind paths against the recipe folder or the host package's `BindRoot`, volume names against the stack), so moving a checkout can change it;
- ports, network mode, owner, attachments and aliases;
- resources, capabilities, devices, GPUs, privileges, health check, dependency conditions and policies, user labels.

Not covered: `pullPolicy`, hooks (their own `dill.down-hooks-sha256` label), volume driver, options and labels, the recipe's path, and image content (reported as `image_id`).

A service with secrets uses `SecretServiceConfigHash`: the payload plus, per grant, name, target, owner, mode, the `variable` if one is named (omitted otherwise) and a **digest of the secret file's content**, so a changed file recreates the service.

## Adding a field

It must marshal to nothing when unset or at the engine default (`json:",omitempty"`, normalized first). Also:

1. A golden hash computed **before** the change, proving an unchanged service keeps it (`TestServiceConfigHashStableAcrossSchemaForms`, `TestPropagationAndHostnameHashStability`).
2. A test that setting it changes the hash and shows as a named `plan` diff.
3. Append it after existing fields: order is part of the encoding.

## Breaking changes

Anything that changes payload bytes for an unchanged service: a field not omitted when unset, renaming or reordering, different normalization or path resolution, another algorithm, key, salt or secret domain, or adding an input such as pull policy. Every affected container then shows `config_hash` and is recreated, stateful ones too. Stricter validation and other labels are not breaking.

An intended break needs the owner's decision, a release note, plan-before-apply, and updated golden tests. Downgrading afterwards recreates again.

## Where secrets can show

| Surface | Plaintext | Unkeyed hash over env or secret values |
|---|---|---|
| `dill.config-hash` label | no | **yes** |
| user `labels` | your own values | in the hash |
| `plan`, `diff` | env values are `[redacted]` | `--format json` has a `config_hash` diff with both hashes; the text leaves it out beside another difference and says `configuration` when it is the only one |
| `dill config` | env `[redacted]` unless `--show-env`; other fields as written | no |
| `validate` and CLI errors | no value of `environment` or of a variable the recipe reads, if it has 4 characters or more; a literal in a source line Pkl quotes is shown | no |
| `-v` debug logs | only through error text | no |
| `diagnostics` | only logs you include | no |

Anyone holding a hash and the rest of the service can confirm a guess offline, so use high-entropy values. The label stays unkeyed: whoever can read it can already read the environment through `inspect`, and every client deploying to an engine must compute the same value. Digests from the `host` package are keyed. Changing that is the owner's decision.

Tests: `cmd/dill/secret_sentinel_test.go`, `internal/config/hash_evidence_test.go`, `internal/log/callsites_test.go`.
