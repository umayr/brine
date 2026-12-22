# Config hash policy and secret-safety evidence

The `dill.config-hash` container label is the fingerprint Dill compares to decide
that a running container no longer matches its desired service. This page
records what it covers, how fields are added without moving existing hashes, and
what counts as a breaking change. It describes current behavior; there is no
hash version field or migration mechanism.

## What the hash covers

`config.ServiceConfigHash` (`internal/config/hash.go`) is the lowercase hex
SHA-256 of one JSON document, the *payload*, built by `serviceHashPayload` from
the normalized service. There is no salt, key or domain prefix. The payload
covers, in struct order:

- identity and process: service name, image reference as written (not its
  resolved digest), container name, restart policy and retry limit,
  environment, command, entrypoint, user, init, working directory, hostname,
  stop signal and grace period, ulimits, sysctls, TTY, stdin, shm size, DNS
  settings, extra hosts, groups, platform, logging, read-only root filesystem;
- storage: each mount's type, **resolved** source, target, read-only flag,
  non-default propagation and non-default tmpfs options. Relative bind sources
  are resolved against the config file's directory (through the host package,
  against `Recipe.BindRoot` when it is set) and volume names against the
  stack, so the hash follows the effective host path or engine volume, not the
  spelling or the checkout location;
- networking: ports, network mode and owner, resolved network attachments with
  their explicit aliases;
- limits and privileges: normalized resources, cpuset, capabilities (sorted),
  devices (sorted), privileged, `noNewPrivileges`, PID mode;
- health check, dependency conditions and policies, and user labels.

It does not cover: pull policy, `dependsOn` order (only conditions and
policies), lifecycle hooks (their digest is the separate
`dill.down-hooks-sha256` label), volume driver, driver options and volume
labels (reported as a volume action by `plan`), the config file path, and the
image's resolved content (a moved tag or rebuilt image is reported as
`image_id` by comparing the local image ID with the container's).

A service that grants secrets uses `SecretServiceConfigHash`: SHA-256 over the
domain `dill-secret-hash/1`, the same payload, the target identity and the
grants as references (name, source, revision, target, owner and mode). Secret
content and host paths are not inputs; a new revision changes the hash.

`plan` and `diff` report a changed hash as a `config_hash` entry, plus a named
entry for each field they can compare (`image`, `image_id`, `volume./path`,
`memLimit`, `env.NAME`, ...). Tests that pin this:
`internal/plan/diff_evidence_test.go`, `TestDiffConfigsResourceDrift`,
`TestPinnedImageRepresentationRequiresContentAndDesiredProvenance`.

## Adding a field without changing existing hashes

A field added to the payload must marshal to nothing while it is unset or at the
engine default. Use `json:",omitempty"` and normalize before hashing (an
explicit default hashes like an omitted value, as `propagation = "rprivate"`
does). #215 (`restartRetries`) and #218 (the runtime fields: stop signal and grace
period, ulimits, sysctls, TTY, stdin, shm size, DNS) did this; earlier examples
are `capDrop`, `noNewPrivileges`, `pidMode`, propagation,
`hostname`, logging, platform and the runtime fields.

A new field also needs:

1. a golden hash computed **before** the change, asserting an unchanged service
   still produces it (`TestServiceConfigHashStableAcrossSchemaForms`,
   `TestPropagationAndHostnameHashStability`);
2. a test that the field's presence changes the hash and appears as a named
   `plan` diff;
3. the field placed after existing fields in the payload struct, because field
   order is part of the encoding.

## What counts as a breaking hash change

Any change that alters the payload bytes of a service that did not change, even
though its meaning is the same. Every affected container then shows a
`config_hash` diff and `dill up` recreates it, including stateful services. For
example:

- adding a payload field that is not omitted when unset, or reordering or
  renaming a field;
- changing a value's normalization or encoding (sorting, case, units, path
  resolution, default handling);
- changing the algorithm, adding a salt or key, or changing the secret-hash
  domain;
- adding or removing an input such as pull policy or volume driver options.

Not breaking: an omitted-when-unset field, a stricter validation that only
rejects configurations that were previously invalid, and changes outside the
payload (plan rendering, other labels).

## How a version bump would be handled

Today there is no hash version in the label, so an intended breaking change is a
one-time recreate of every deployed service whose payload changes. It needs the
owner's decision, a release note that says so, and a plan-before-apply
rollout (`dill plan` shows `config_hash` for every service). The golden-hash
tests are updated in the same change and the old value stays in the history.
Do not downgrade after upgrading: an older Dill sees the new labels as drift
and recreates again.

## Secret-safety evidence

What can leave Dill, by surface, and whether it can carry (a) a plaintext secret
value or (b) an unkeyed hash over inputs that include environment or secret
values. Sentinel tests: `cmd/dill/secret_sentinel_test.go`,
`internal/config/hash_evidence_test.go`,
`internal/preflight/secret_evidence_test.go`,
`cmd/dill/named_digest_key_test.go`,
`internal/log/callsites_test.go`.

| Surface | Where | (a) plaintext | (b) unkeyed hash incl. env/secret |
| --- | --- | --- | --- |
| `dill.config-hash` label | `orchestrator/docker.go:395-403`, `podman.go:275-283` | no | **yes**: SHA-256 over the payload, which includes environment values |
| `dill.down-hooks-sha256`, `dill.secret-enabled`, broker labels | same, `secrets.go:11`, `broker_secrets.go:13-15` | no | hooks digest covers hook commands, not env |
| user `labels` | same (`svc.Labels`) | operator's own values, by design | in the config hash |
| `plan`/`diff` text and JSON | `plan/plan.go` (`diffConfigs` env loop), `plan/render.go` | no: every env value is `[redacted]` (empty stays empty; a key missing live shows `[unset]`), whatever the key name | `config_hash` diff prints the live label hash and the desired hash |
| `dill config` | `cmd/dill/config.go` | no: every env value is `[redacted]` unless `--show-env`; other fields are printed as written | no |
| `validate`, CLI errors | `cmd/dill/misc.go`, `config/loader.go` | a local Pkl type error can quote the offending value and source line (the agent and `operation` results replace it with fixed text) | no |
| debug logs (`-v`..`-vvv`) | `internal/log/log.go`; 36 call sites | only through error text, as above; keys are on a reviewed list | no |
| preflight input digest | `preflight/config_input.go`, `canonical.go` | no | CLI: yes, carries each service's desired config hash. Agent: keyed |
| preflight live container digest | `preflight/live.go` | no | never published; covered by the selection digest |
| selection digest | `preflight/canonical.go` | no | CLI: yes, through the input and live digests. Agent: keyed |
| HTTPS preview, status, journal | `agentcmd/deployment_preview.go`, `deployment_history.go:34-56`, `deployment_status_errors.go` | no: fixed messages, closed error vocabulary, no env | candidate and selection digests are keyed by the agent |
| HTTPS broker requirements and review | `brokersecret/requirements.go`, `cmd/dill/broker_cli.go` | no | keyed by the agent: `configDigest` and the plan's `config_hash` |
| HTTPS inspect | `hostagent/inspect.go:60-80,176` | env **keys** only; `command` and mount sources are returned | no |
| HTTPS reveal | `hostagent/reveal.go:148-164` | yes, by design: signed interactive `env.values` grant | no |
| diagnostics bundle | `cmd/dill/diagnostics.go` | counts and states only; raw application logs only for services named with `--include-logs` | no |
| rendered artifacts | `plan/render.go`, `config.go` | as `plan` and `config` above | as above |
| file-secret content | `secretfile`, `config/hash.go:205-250` | never read by the commands above | no: references (name, source, revision) only |

Class (b) means the hash is not a place to read a value, but anyone who has it
and knows the rest of the service can confirm a guess offline.

**The container label stays unkeyed.** It can only be read by someone who can
already read the container's environment in plaintext through the same engine
inspect call. It must also match across every client that deploys to an engine
(CLI, Brine, host agent): a key they did not all share would make them recreate
each other's containers, and losing it would recreate everything.

**Digests the host agent returns are keyed** with HMAC-SHA256 under a per-agent
key, because they leave the host; see
[agent digest key](host-agent-https.md#agent-digest-key). The CLI and
`dill broker-local` compute plain SHA-256 for a caller on the same machine
who supplies the configuration. Keep environment values high-entropy if you pass
those digests, or the label, anywhere else.

Keying or unkeying the label changes every hash and is the owner's decision.
