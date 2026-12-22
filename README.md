# Dill

**Secrets:** services can mount [secret files that live on the target](docs/secrets.md). Central static-secret delivery uses the separate, explicitly provisioned [broker contract](docs/broker-secrets.md). The Alpha disposable profile and strict file-secret entrypoints were removed; see [retired entrypoints and retained protections](docs/retired-secret-entrypoints.md).

See the [roadmap](ROADMAP.md) for the Dill/Brine vision, ownership boundaries,
phased implementation tickets, and evaluated experimental Pkl design examples.
The roadmap describes planned work, not additional features of the current schema.

Dill is a strictly-typed, configuration-as-code orchestrator built with Pkl and Go. It serves as a modern alternative to Docker Compose, catching validation errors before runtime and providing native support for both Podman and Docker.

## Setup

For releases that provide `SHA256SUMS`, download it and the
`dill-<os>-<arch>` binary for your system from the
[same GitHub release](https://github.com/umayr/dill/releases). In the download
directory, verify the binary before renaming or running it (replace the example
asset name as needed):

```sh
asset=dill-darwin-arm64
entry=$(grep -Ex "[0-9a-f]{64}  ${asset}" SHA256SUMS) &&
  printf '%s\n' "$entry" | shasum -a 256 -c
```

On Linux, you can use `sha256sum -c -` instead of `shasum -a 256 -c`.
Proceed only if the check succeeds. The manifest covers the Dill CLI binaries,
not the Pkl schema or toolchain. It checks the download against the published
digest; it is not a signature and cannot protect against a compromised release.

To build from source, install Go and run `make build`. The verified Pkl
toolchain pin and release-asset SHA-256 digests live in
`internal/loader/pkl-toolchain.json`. To install the pinned Pkl locally, run
`python3 scripts/install-pkl.py /path/to/pkl` and use
`PKL=/path/to/pkl make validate`.

Dill uses `DILL_PKL_PATH`, then `pkl` on `PATH`, before downloading the pinned
binary. Explicit and PATH binaries are operator-managed and are not verified or
version-checked by Dill. Managed downloads and their versioned cache are checked
against the embedded digests; the legacy unversioned cache is not reused.
`DILL_PKL_SHA256`, its platform-specific variant, and
`DILL_ALLOW_UNVERIFIED_PKL_DOWNLOAD` are no longer supported and cause an
explicit error; unset them or use `DILL_PKL_PATH` for a separately managed binary.
See [schema release and migration notes](docs/schema-release.md). What the container config hash covers, how fields are added without recreating services and what counts as a breaking change: [config hash policy](docs/config-hash-policy.md).

## Usage

**Pruning is opt-in for ordinary CLI deployments.** `dill up` retains containers for services removed from the project. `dill plan` names the containers it would keep this way. Review `dill plan --prune` before `dill up --prune`; full-stack pruning removes owned orphans before executing the service graph, and a later service failure does not restore them. Partial service selection does not prune other services. `dill diff` remains an inventory comparison and can report omitted services even when ordinary `up` will retain them. Remote checked deployments retain their existing no-prune policy. Each Dill process limits Docker and Podman image pulls to two concurrent transfers; independent processes do not share this limit.

By default, Dill uses the Podman socket. You can switch to Docker by setting `engine = "docker"` in your configuration. Use `--engine-socket unix:///absolute/path` to pin all engine operations to one local endpoint instead of ambient defaults; see [endpoint precedence and limitations](docs/local-engine-endpoints.md). This is not authenticated target identity, trusted contexts, cross-process locking or a machine mutation API. Run `dill caps --engine podman` for known adapter limits; see the [capability matrix](docs/capabilities.md) for migration notes and verification gaps.

```
dill [flags] [command]

Commands:
  up        Start all services (default)
  down      Stop and remove dill-managed services; retain networks
  teardown  Remove containers and images; retain volumes and networks
  stop      Stop services without removing containers
  start     Start previously stopped containers
  restart   Restart services
  ps        List containers in the stack
  status    Show stack status
  logs      Fetch container logs
  pull      Pull service images without starting
  images    List images used by the config
  volumes   List stack-owned volumes
  catalog   Print what the config exposes to other tools (JSON, no engine)
  secrets   requirements|status|write|remove target secret files (JSON)
  exec      Execute a command in a running container
  plan      Show what would change if you ran up
  diff      Show desired vs live changes
  stacks    List dill-managed stacks (alias: ls)
  doctor    Check local dill, Pkl, and engine readiness
  caps      Show known adapter limitations as JSON
  rm        Remove stopped containers in the stack
  wait      Wait for services to become ready
  port      Print published ports for a service
  top       Show processes in a running container
  cp        Copy files between a container and the host
  config    Print the resolved config (env values redacted)
  init      Create a starter compose.pkl
  validate  Check a .pkl config file for errors
  fmt       Format a .pkl config file in-place
  version   Print the dill version

Flags:
  -f <path>         Path to .pkl config file (default: compose.pkl)
  -p, --stack-name  Override the stack name (also --project-name)
  --engine          Override the config engine (podman or docker)
  --engine-socket   Pin a local endpoint (absolute path or unix:///path)
  --timeout <dur>   Timeout for the stack to become ready (default: 5m)
  --env-file        Load KEY=VALUE pairs before evaluating config
  --force-recreate  Recreate matching containers during up
  --dry-run         Show intended changes without mutating containers
  --quiet           Suppress progress output
  -y, --yes         Assume yes for destructive prompts
  -v / -vv / -vvv / -vvvv   Verbosity (info / debug / debug+caller / +timestamps)
  -v=N              Numeric verbosity
```

To deploy a stack:
```
DB_USER=admin DB_PASSWORD=secret ./dill -v -f examples/overrides/my-server.pkl up
```

To tear it down:
```
./dill -f examples/overrides/my-server.pkl down
```

To inspect and operate on a stack:
```
./dill -f examples/fullstack/compose.pkl status
./dill -f examples/fullstack/compose.pkl plan --format json
./dill -f examples/fullstack/compose.pkl logs --follow --tail 100 web
./dill -f examples/fullstack/compose.pkl wait web
./dill -f examples/fullstack/compose.pkl exec web sh
```

For machine-readable output, `ps`, `status`, `plan`/`diff`, `stacks`,
`doctor`, `images`, `config`, `catalog`, `validate`, `version`, and `port` support `--format` where applicable.
[`dill catalog`](docs/catalog.md) is the versioned, value-free list of services,
published ports, names, health checks and `catalog.*` labels for reverse proxies,
uptime monitors and DNS tooling.
`dill config` prints every environment value as `[redacted]`; pass `--show-env` to
print them.
Lifecycle commands accept service names as positional arguments, for example
`dill up web`, `dill restart web`, or `dill down web`. Use `--no-deps` with
`up`, `start`, or `restart` when you intentionally do not want dependency services
included.

`plan` is CI-oriented: it exits non-zero when changes are detected. `diff`
renders the same desired-vs-live information but exits zero unless the command
itself fails. Validation evaluates the current schema and checks normalized
ports, mounts, resources, reserved labels and the entire `dependsOn` graph before
engine access, including when selecting services or using `--no-deps`. Invalid
mount targets must be absolute container paths. `validate --stdin` resolves
relative imports against the directory of `-f` and requires it to be writable.

`validate --format json` returns `valid: false`, an `error` string, and a `kind`
(`invalid_input`, `evaluator_failure`, or `operational_failure`) on failure.
Plan/diff JSON failures return an `error` string and the same `kind`; successful plan/diff JSON retains
its existing shape. Diagnostics are written to stderr. JSON doctor retains its
checks array but now exits nonzero if a check fails. These failure shapes are
unversioned CLI output, not the experimental metadata-only operation protocol.
Scripts that previously relied on successful JSON validation/doctor exits for failed checks
must handle the new nonzero exit.

Any failed Pkl evaluation is `evaluator_failure` with exit 1. That includes type
and constraint failures from `dill.pkl`, such as `image = 42` or
`name = "Bad Name"`, as well as syntax, import and trust failures: the pinned Pkl
only tells them apart in its prose. Configuration that evaluates but fails Dill's
own checks exits 2. Scripts should treat `evaluator_failure` as a configuration
that needs its author's attention, not as an engine failure; see
[classifying evaluation failures](docs/machine-output.md#classifying-evaluation-failures).

Unknown configuration,
service and nested schema-object properties and duplicate JSON keys are rejected;
additional top-level Pkl module properties remain supported. Effective container
names must be unique after applying stack-name overrides, including names derived
from service IDs. Existing colliding configurations must be renamed before use.

`networkMode` accepts only `"bridge"`, `"host"` and `"none"`. Use `networks` to
join named networks and `networkOwner` to share another service's namespace.
`"host"` and `"none"` are validated at load: they cannot be combined with `ports`
(engines silently ignore them), `networks` or `networkOwner`. Offline validation
does not inspect target capabilities or state.

`down` and `teardown` retain existing stack networks and report an error:
Docker and Podman cannot safely distinguish every network ID from a network name
during concurrent replacement. Verify ownership and prevent concurrent changes before
removing a retained network manually. See [lifecycle failures](docs/lifecycle-failures.md).

`rm` and `teardown` prompt before destructive removal; pass
`--yes`/`-y` for automation. `stop` and `down` do not prompt.

### Roll back a failed update

`dill up --rollback` keeps each container it replaces, stopped and renamed to
`NAME.dill-previous`, until every selected service is ready. If one fails, the
timeout passes or you interrupt it, Dill removes the new containers and puts
all the previous ones back: the same containers, with their settings and
anonymous volumes. The command still fails, and names the restored services.
Without the flag, `up` removes the old container first and restores nothing.

- **It restores containers, not data.** A database the new version migrated
  stays migrated. Dill warns when a replaced service has writable mounts: back
  up first.
- It refuses, before changing anything, an update that `--prune` would remove
  services from, that replaces a service in a `networkOwner` relationship, or
  that runs lifecycle jobs.
- "Ready" is what `up` waits for: a declared health check, otherwise a running
  container. Declare a health check, or an update that starts and then fails
  counts as good.
- An image the previous container uses is not removed, but `dill plan` still
  shows the update as pending afterwards.

If Dill is killed partway, `plan` and `up` refuse the stack until you choose:
`dill recover --previous` puts the previous containers back, and
`dill recover --current` keeps the new ones and removes the previous. Until
then, an engine restart can start a previous container whose restart policy is
`always`.

### Save data before an update

A service's `snapshot` block names a command, run in a container of its own,
that saves its data before an update changes its image:

```pkl
snapshot {
  image = "docker.io/library/postgres:17"
  saveWhile = "running"
  save = List("sh", "-c", "pg_dumpall -h db -U postgres > /backups/$DILL_SNAPSHOT_ID.sql")
  mounts { new VolumeMount { volume = "backups"; target = "/backups" } }
  keep { count = 5 }
}
```

The host agent's library runs it and records each save. Dill removes no saved
data.

The block can instead name a command of the host's own, which the program that
embeds the library configures:

```pkl
snapshot = new HostSnapshot { host = "zfs"; keep { count = 5 } }
```

While such a command may still be running, nothing starts the service: an empty
`dill-snapshot-…` volume marks it. A host agent settles it, or once you know the
command has ended, remove the volume the refusal names.

`dill up` has nowhere to record a save, so it refuses to replace a service with
a `snapshot` block on another image unless `--skip-snapshots NAME` says to do so
without saving. After `dill down`, `dill up` has no container to compare with
and replaces without a save. The package documentation of `host` says what a
failed save leaves.

### Remove stored copies

`keep` only marks old snapshots expired. A snapshot block can also say how to
delete a copy, and the host library does so when an `up` asks for it
(`RemoveSnapshots`); `dill` cannot. It cannot be undone. A container block names
a command:

```pkl
remove = List("sh", "-c", "rm -f /backups/$DILL_SNAPSHOT_ID.sql")
```

The service's own volumes and binds are read-only to that command, so keep the
copies somewhere else. It must exit 0 only when nothing is left of that ID: put
`expect` on the mount that holds the copies, so that an unmounted share does not
look empty. Only snapshots saved with the block's present mounts and environment
are removed.

A host block has `remove = true`, and the host has to allow its command to
remove. Dill knows such a command only by name, so a change in what the host
does under it is not seen, and nothing keeps it from the service's data.

The limits of the read-only protection, and what a failed removal leaves, are
under "Removing stored snapshots" in the [host package](host/doc.go).

### Restore a snapshot

The host library puts a saved snapshot back when an `up` asks for it; `dill`
cannot. A container block needs a `restore` command, run like `save` while the
service is stopped:

```pkl
restore = List("sh", "-c", "rm -rf /data/* && tar -xf /backups/$DILL_SNAPSHOT_ID -C /data")
```

The current data is saved first, and the service runs on the image the snapshot
was taken from. A restore that does not succeed leaves the data **unknown**:
nothing, `dill start` and `dill up` included, starts the service until a host
agent restores it again or accepts the data. The package documentation of `host`
has the details.

### Pin images with `dill.lock`

Run `dill -f compose.pkl lock` (`dill lock --file compose.pkl` also works) beside a trusted project, review the generated sibling `dill.lock`, and commit it with the configuration. Lock generation resolves service **and job** references to registry manifest digests (the index digest for multi-platform images), not engine-local image IDs. Repeating the command preserves matching entries. Use `dill -f compose.pkl lock --update web` to refresh the entry named `web`; review the diff before deploying. Neither command deploys anything. A failed generation leaves the previous lock in place.

Configuration loading uses the lock when present and rejects stale, missing, or extra entries. A changed registry tag cannot silently change the selected image, even with `pullPolicy = "always"`. If the pinned digest disappears from the registry and is not available locally under the requested policy, deployment fails; update the lock deliberately rather than expecting a tag fallback. Projects without a lock retain tag-based behavior. Include the lock alongside the entrypoint in every deployment snapshot; deliberately omitting it selects unlocked behavior. A lock pins images, not external volumes, bind contents, or database state.

### Sharing a host with a deploy agent

A program that deploys through Dill's `host` package, such as the Brine agent, leaves a state marker on the engine: an empty volume named `dill-state-<hash>`, labelled `dill.state-marker`, that names its state folder. Opening the package leaves the marker, so a program should open it only where it deploys: a marker left by a read-only agent still makes the CLI use that folder. While a marker exists, `up`, `down`, `teardown`, `stop`, `start`, `restart`, `rm` and `job` take that folder's lock on the stack before they change anything. If the agent is deploying the same stack, the command says so and waits, up to `--timeout`; while the command holds the lock, the agent declines that stack as busy. Other stacks never wait. `--dry-run`, read-only commands and `pull` take no lock.

The command refuses, and says why, when it cannot use the folder: the folder does not exist on this machine, this user cannot open it, it belongs to another user, or it is not the folder the marker names. The last case covers a CLI on a Mac whose engine runs in a VM: a folder at the same path on the Mac is not the agent's. Run the command on the engine's host as the user that owns the folder, or deploy through Brine. Several markers that name different folders are refused too; remove the ones no agent uses with `docker volume rm`.

When an earlier agent deploy of the stack ended with an unknown outcome, the command prints a warning naming the request and goes ahead. Brine keeps refusing that stack until someone acknowledges the request there.

Without a marker nothing changes: the CLI uses no folder and takes no lock. A removed marker, for example after `docker volume prune -a`, comes back the next time the agent opens its state folder or starts a deploy; until then the CLI runs without the lock.

### Service entrypoints and privileged deployment

`entrypoint = List("/bin/sh", "-c", "…")` overrides the image entrypoint as an argument vector; omit it to inherit the image default. `command` remains a separate argument list.

`privileged = true` requests host-level privileges; the declaration alone does not authorize them. For trusted workloads only, explicitly pass `dill up --allow-privileged --engine-socket /absolute/path/to/socket` on the operator machine. Docker and Podman must report rootful operation. Do not expose this flag through unattended or remote deployment: checked execution does not grant this authority. Rootless Podman cannot provide equivalent host access.

The same authorization is required for services whose `capAdd` contains `SYS_ADMIN`, `SYS_MODULE`, `SYS_RAWIO`, `SYS_PTRACE`, `BPF`, `PERFMON`, `MAC_ADMIN` or `DAC_READ_SEARCH`, because each can grant host-level access. Without `--allow-privileged` the deployment is refused before the engine is opened and the error names the capability. Other capabilities in `capAdd` need no extra authorization.

`pidMode = "host"` shares the host's PID namespace, so the container can see and signal every host process. It needs the same `--allow-privileged` authorization and is refused the same way, with an error that names `pidMode`. `capDrop` and `noNewPrivileges` only remove privileges and need no authorization.

### Export a local diagnostics bundle

`dill diagnostics -f compose.pkl --output report.tar.gz` creates a new owner-only archive. It records versions, service states, configured health-check readiness and plan counts, not environment values, raw inspect results, project files or credentials. Unavailable observations remain unknown. To include an offline operation outcome, supply `--state-dir`, `--journal-id` and `--request-id` from the original request; an unavailable journal does not establish success.

Logs are omitted unless explicitly selected, e.g. `--include-logs web --since 15m`. Up to eight services, 200 lines and 256 KiB per service; partial reads are marked. **Application logs are not guaranteed secret-free. Review locally before sharing.** Nothing is uploaded and existing files are not overwritten. Use on trusted local projects only: loading a configuration evaluates Pkl.

### External commands

Dill can launch a separately installed executable named `dill-NAME` on `PATH`
when invoked as `dill NAME`. For example, if `dill-example` is installed,
`dill example --help` passes `--help` to that executable. Built-in commands
always take precedence. The executable runs with the caller's permissions,
environment and terminal; it is trusted code, not a sandbox or an authorized
secret provider. Install extensions only from sources you trust.

External dispatch requires the command as the first argument: Dill's global
flags before an extension name are not forwarded. An extension defines its own
options. No extensions are bundled or downloaded by Dill.

#### Optional local status service

`make build-serve` builds the separate experimental `dill-serve` Unix-socket
service. It exposes health and status and, when explicitly configured, accepts
trusted project snapshots for staging. It cannot deploy services or deliver file
secrets. Snapshots themselves may contain secrets. The standalone `dill` build
remains independent. See [installation and security requirements](docs/dill-serve.md)
and [snapshot staging](docs/snapshot-staging.md).

#### Optional Compose importer

`make build-import` builds `bin/dill-import` separately. Put it on `PATH`, then
run `dill import compose compose.yaml > compose.pkl` (or invoke `dill-import`
directly). Review the generated file before deployment: it may contain
plaintext environment values. Use `--schema URI` before the input filename to
select a schema; the default is an immutable Dill schema source revision. For offline evaluation use the `dill.pkl` from the same Dill revision as the importer. The importer
does not fetch schemas, evaluate Pkl, contact an engine, or modify files itself.
Its output uses the schema's default engine (currently Podman); select the
appropriate engine before deploying.

To move a running Compose stack, pass `--compose-project NAME --pin-volumes` so the
existing named volumes are referenced as retained external volumes, then run the
read-only `dill cutover` report before touching any container. See
[Compose-to-Dill cutover](docs/cutover.md).

The importer translates short-form `depends_on` to explicit `started` edges (not the readiness-aware `ready` default). Long-form edges can also wait for an explicit health check or successful completion. Native dependency objects can declare `required = false` and `onReplace = "restart"` or `"recreate"`. Ordinary `up` shows dependent actions when an owner is replaced; it refuses to disrupt an existing unselected consumer. A restart preserves the consumer container ID. An observed failed optional condition is reported as partial, not success. Successful consumers are retained; unknown engine state and deadlines are not optional. Ordinary configured stop and removal attempt selected dependents before their prerequisites. See the [dependency mapping and limits](docs/compose-import-compatibility.md#dependencies).

The importer accepts explicit images, string-valued environment and label maps or `KEY=value` lists,
quoted published TCP/UDP port mappings, and absolute bind mounts: the long form with
`type`, `source`, `target`, optional `read_only`, and an explicit
`bind: {create_host_path: false}`, or the short form `/host:/container[:ro|rw]`.
Dill's bind mounts never create a missing host path (Compose does by default), so a missing
source fails `dill up`; see the [bind mount notes](docs/compose-import-compatibility.md#bind-mounts). `up` [finds this before it stops anything](docs/lifecycle-failures.md#up-fails-before-it-disrupts). Top-level `name:`, `container_name`, managed and external named volumes (with optional `driver`, `driver_opts`, `labels`), literal command/entrypoint vectors, string labels and users, ordinary restart policies, and the resource and privilege fields `mem_limit`, `mem_reservation`, `cpus`, `cpu_shares`, `cpuset`, `pids_limit`, `init`, `privileged`, `cap_add` and `devices` are supported, as are `read_only`, `group_add`, `platform`, `working_dir`, `hostname`, `extra_hosts`, `logging`, service-level `tmpfs` and a shell-form `command` string (see the [mappings](docs/compose-import-compatibility.md#resources-devices-capabilities-and-privileges) and [process fields](docs/compose-import-compatibility.md#process-filesystem-and-logging-fields); `privileged` and dangerous capabilities still need `dill up --allow-privileged`). It rejects builds, undeclared volume mounts, Compose restart propagation, aliases and implicit environment values. Compose `${VAR}` interpolation is translated to Pkl that reads the evaluation environment, so values come from `dill --env-file FILE` or the process environment at deploy time and are never baked into the generated file; see [interpolation](docs/compose-import-compatibility.md#interpolation). `network_mode: service:vpn` maps to a [managed network owner](docs/managed-network-owner.md); `network_mode: host` and `none` map to `networkMode` (rejected with `ports` or `networks`); other network modes are not inferred. Service `networks:` (list, or mapping with `aliases`) and top-level `networks:` (`external: true` with optional `name:`, or plain bridge networks) map to [network attachments](docs/networks.md); see the [compatibility notes](docs/compose-import-compatibility.md#networks). It does not infer
volume adoption of Compose-created volumes or host bind-mount safety. Review the
result, select the correct engine and run `dill validate` and `dill plan`
before applying; conversion does not guarantee equivalent runtime behavior.

### Public Go core

The Go package `github.com/umayr/dill/core` exposes status, ordinary read-only
planning, stack-wide down, and ordinary unqualified deployment. `Status` reports
individual inspection failures in its snapshot; `ComputePlan` and `Deploy`
reject [secret grants](docs/secrets.md), and `Down` reports partial cleanup attempts. `Deploy`
shares ordinary CLI orchestration, including ownership checks, pull and replan,
orphan removal and dependency ordering. A deployment error can follow successful
mutations; it is not a transactional receipt or rollback guarantee.

Callers must supply normalized configuration, an explicit stack and dependencies,
select and authorize endpoints, and coordinate concurrent operations. The engine
openers require explicit Docker or Podman endpoints. Most caller-supplied engines
remain caller-owned; `Deploy` closes the engine returned by its opener. `LoadConfig`
inherits process environment and can use the network; it is not a sandbox or a
per-request environment isolation mechanism. See the Go API documentation for
the precise ownership and validation contracts.

The core has no access to Brine known-secret records, downgrade guards, proof,
authorization or coordination policy. Callers must enforce those policies and
must not use ordinary core operations to bypass checked or qualified operations.
File-secret delivery is not exposed. This package is not a complete lifecycle
API, and deploy is not integrated into the experimental service.

### Experimental protocol foundation

`dill protocol` discovers `dill.dev/1`; `dill protocol run` checks one strict
metadata request through EOF. No flags, config, Pkl, engines, artifacts or
providers are accessed. `dill caps` is unchanged. This implemented experimental
foundation is metadata-only. Its `protocol-foundation-1` gate passes after
independent review, passing full final-head CI and merge to main; #19 remains open for
its full acceptance criteria. See the
[wire contract and support matrix](docs/design/protocol-contract-19-proposal.md).

Only connected Unix stream sockets on **Linux** are supported. macOS currently
fails closed for all descriptors: its public per-call `MSG_DONTWAIT` send flag
did not prevent blocking under pressure. Ordinary shell pipes, files and
terminals also fail closed (exit 1), even for discovery. On Linux, a small
Python launcher can pass three socketpairs without changing shared fd flags.
Python 3 sockets are non-inheritable by default; keep both ends non-inheritable
so the child receives only the endpoints explicitly mapped to stdin/out/stderr,
not the launcher's peers (which would suppress EOF/EPIPE):

```python
import select, socket, subprocess, time

pairs = [socket.socketpair() for _ in range(3)]  # non-inheritable by default
assert all(not s.get_inheritable() for pair in pairs for s in pair)
parents, children = zip(*pairs)  # stdin, stdout, stderr
try:
    with subprocess.Popen(["./bin/dill", "protocol", "run"],
                          stdin=children[0], stdout=children[1],
                          stderr=children[2], close_fds=True) as child:
        try:
            for s in children:
                s.close()
            parents[0].sendall(b'{"protocolVersion":"dill.dev/1",'
                               b'"operation":"protocol.check","requiredFeatures":[]}')
            parents[0].shutdown(socket.SHUT_WR)  # EOF is mandatory
            pending, data = list(parents[1:]), [bytearray(), bytearray()]
            deadline = time.monotonic() + 8  # launcher guard, not server implementation
            while pending:
                left = deadline - time.monotonic()
                if left <= 0:
                    raise TimeoutError("protocol child")
                ready, _, _ = select.select(pending, [], [], left)
                for s in ready:
                    chunk = s.recv(4096)
                    if chunk:
                        data[parents[1:].index(s)].extend(chunk)
                    else:
                        pending.remove(s)
            code = child.wait(timeout=max(0.01, deadline - time.monotonic()))
            print(code, data[0].decode(), data[1].decode())
        finally:
            if child.poll() is None:
                child.kill()
                child.wait()
finally:
    for pair in pairs:
        for s in pair:
            s.close()
```

A client must validate the NDJSON sequence and final, not infer success solely
from exit 0. Missing/truncated output is unknown. Acquisition has a 5-second
budget, then output has **one total 1-second budget** (including stderr), subject
to normal OS scheduling. A broken/full output may prevent any final/diagnostic.

#### Notes

- `logs` uses `--follow` (short form `-n`/`--tail` still apply). `-f` is
  reserved everywhere for the config-file path, never for following logs.
- `stacks` and `doctor` can run without a config file. `stacks` therefore has
  no config to derive an engine from and defaults to Podman; pass
  `--engine docker` to list Docker stacks.

#### Exit codes

| Code | Meaning |
|------|---------|
| `0`  | Success (including `diff` with drift and `doctor` with no issues) |
| `1`  | Operational failure, `plan`/`doctor` detected drift or issues |
| `2`  | Invalid configuration or usage error (unknown command, bad flag, unknown service, invalid format, `-f -`, duplicate published port). `diagnostics` follows the same split: 2 for rejected configuration, 1 for Pkl evaluation failure |

## Following an ordinary deployment

| If you're debugging… | Start here |
|---|---|
| A value that differs from the Pkl source | [`config.Load`](internal/config/loader.go) evaluates and decodes the project; [normalization](internal/config/normalize.go) turns ports and mounts into the values the planner and adapters use. |
| An unexpected create, recreate, or removal | [`plan.Compute`](internal/plan/plan.go) compares desired services to read-only engine observations. [Port matching](internal/plan/ports.go) accounts for dynamically allocated ports and dual-stack listeners. A remove in the inventory diff does not itself authorize pruning. |
| A command that planned correctly but acted differently | Start at [`runUpConfig`](cmd/dill/up.go). For ordinary `up`, [`core.Deploy`](core/deploy.go) handles service selection, pulls, replanning, and pruning; [`Graph.Run`](internal/dag/dag.go) executes the dependency-ordered actions. |
| A behavior specific to one engine | Follow the [engine interface](internal/orchestrator/orchestrator.go) to the [Docker](internal/orchestrator/docker.go) or [Podman](internal/orchestrator/podman.go) adapter. Compare how both create **and inspect** the same setting: the next plan reads it back. |

For a checked deployment, trace the [agent apply path](internal/agentcmd/deployment_apply.go) instead. Ordinary `core.Deploy` does not supply its authorization or recovery guarantees.

## Testing

Start with `make build test vet validate` with the pinned Pkl on `PATH`. This
checks the tagged Go build, unit tests, static analysis, and schema examples.
Use `make integration-test-offline` for CLI subprocess and fixture tests. It
ignores engine and qualification opt-ins; a green run is not evidence
that either adapter works against a live engine.

For engine behavior, run the same integration suite on each disposable engine:

```
DILL_TEST_ENGINE=docker DOCKER_HOST=unix:///var/run/docker.sock make integration-test
DILL_TEST_ENGINE=podman PODMAN_SOCKET=unix:///tmp/podman.sock make integration-test
```

Run these against a disposable, isolated engine: the tests create and remove
containers, networks, volumes, and images. `make integration-test` requires an
explicit engine selection. Qualification tests (historically named `alpha`)
still require their documented opt-ins even with an engine selected.

Real stacks, shaped like the ones on a homelab host, have their own target and
CI jobs:

```
DILL_TEST_ENGINE=docker make realstack-test                  # the short set
DILL_TEST_ENGINE=docker DILL_REALSTACK=full make realstack-test
```

The full set also needs `DILL_REALSTACK_ENGINE_RESTART`, the command that
restarts the disposable engine, and downloads the released binary it upgrades
from. The recipes are in `test/integration/realstack/`.

Both Make targets build the CLI once per run and share it across test cases.
Set `DILL_BINARY` to an absolute path to test an existing build instead.

Useful integration-test knobs:

```
DILL_BINARY=/path/to/dill       # reuse an existing binary
DILL_TEST_RUN=TestDillCommandUX # pass a -run filter through make
DILL_TEST_TIMEOUT=2m            # default command timeout for fixtures
DILL_TEST_KEEP=1                # keep failed stacks for debugging
```

On macOS, the local helper scripts create VM-backed engines:

```
scripts/integration-colima-docker.sh
scripts/integration-lima-podman.sh
scripts/integration-local.sh
```

The Docker script uses a Colima VM. The Podman script uses a Lima Ubuntu VM,
installs Go/Pkl/Podman if missing, starts a per-user Podman API socket inside
the VM, and runs the same Go integration tests there. On failure, the scripts
dump engine state (`version`, `info`, containers, images, volumes, and networks)
to make cleanup and debugging less guessy.

CI runs the same integration suite against Docker and Podman on GitHub Actions.

## Configuration Schema

Dill configs are `.pkl` files that amend the published `dill` schema. See
[schema release verification](docs/schema-release.md) to check the published URL,
or use the [basic example](examples/basic/compose.pkl) from a Dill checkout
without the package registry:

```pkl
amends "package://pkg.ushd.ca/dill@0.23.0#/dill.pkl"

config {
  engine = "docker"
  services {
    ["web"] {
      image = "nginx:alpine"
      ports {
        new Port { target = 80; published = 8080 }
      }
      pullPolicy = "missing"   // "always" | "missing" | "never"
    }
  }
}
```

Schema properties are camelCase (Pkl convention: `pullPolicy`, `dependsOn`,
`containerName`). JSON output matches. This is a breaking change in v0.5.0;
rename the snake_case properties in existing configs.

Dill rejects existing containers whose `dill.managed`, `dill.stack`, and
`dill.service` labels do not match the desired service, even with
`--force-recreate`. A matching container name does not imply ownership. Choose a
different name or explicitly remove the conflicting container before deploying.

Ownership is checked before pulling images. With `pullPolicy = "always"`, Dill
pulls and recomputes the plan, recreating a container when the local image ID
differs from the image it is running (for example after `dill pull` or a moved
tag). `missing` only pulls when the image is absent; `never` uses the local image
as-is. `up` pulls, and [probes each changing container](docs/lifecycle-failures.md#up-fails-before-it-disrupts),
before it stops anything.

### Names and identifiers

Identifiers are typed in the schema too, so a typo fails at evaluation:

- Stack `name`, and service, job and volume keys: a letter or digit, then
  letters, digits, `_`, `.` or `-` (at most 255 characters). Omit `name` to
  derive one.
- `containerName` and volume `name`: the same characters, at least 2 long.
- `image`: a reference without whitespace (`nginx:1.27`, `ghcr.io/org/app@sha256:…`).
- `user`: `name` or `uid`, optionally `:group` or `:gid`.
- `environment` keys: non-empty, without `=`. `labels` keys: non-empty; the
  `dill.` prefix is reserved and rejected at validation.
- `entrypoint`: a non-empty list with a non-empty executable. `command`: a
  non-empty list (omit it to keep the image command).
- `networkOwner` and network attachment names and aliases: declared names;
  aliases are distinct.
- Secrets: lowercase names, targets under `/run/secrets/`, `mode` `0o400` or
  `0o440`, each secret granted once per service.

### Volumes

Optional project declarations separate **ownership** from mount access. The `VolumeOwnership` enum is `"managed" | "external"`. For example, inside `config`:

```pkl
volumes {
  ["db-data"] { ownership = "external"; name = "existing_postgres_data" }
  ["cache"] { ownership = "managed" }
}
```

Reference these in a service with `mounts`, for example `mounts { new VolumeMount { volume = "db-data"; target = "/var/lib/postgresql/data" }; new VolumeMount { volume = "cache"; target = "/cache" } }`. A `VolumeMount.volume` must name a declaration; undeclared and anonymous volumes are not accepted. Managed declarations accept an optional engine `name`, `driver`, `driverOptions`, and `labels`. Support for a given driver depends on the target; do not store credentials in driver options. Existing managed volumes must match ownership and creation settings. External declarations require an exact name and forbid creation settings. A missing external volume blocks ordinary deployment before creation; do not concurrently remove volumes during deployment. `dill plan` shows the creation/reuse decision for referenced declarations with custom settings. Neither declaration grants permission to delete volume data. This is an ordinary CLI feature, not a checked remote volume-provisioning contract. A declaration with no `name`, `driver`, `driverOptions` or `labels` behaves exactly like the stack-scoped volume Dill created before declarations were required, including in the checked profiles that refuse customised volumes.

#### Volumes an image declares

An image can declare `VOLUME` paths. Where the recipe mounts nothing over such a path, the engine gives each container an anonymous volume. When `dill up` replaces the container, it mounts the old one's anonymous volumes in the new one, at the same paths. `plan` lists them, and `up` prints each volume's name and path before it removes the old container.

Which volumes are anonymous comes from the engine. Docker before 23 did not record it, and a later Docker does not add the record to older volumes, so on Docker any volume named with 64 hex digits counts too: the name Docker gives a volume it was not asked to name.

This lasts only as long as a container holds the volume. `dill down` followed by `up` starts with empty volumes, as with Compose, and so does an `up` after the container was removed by hand. **Declare a volume for any data you care about.**

If a container that carries such a volume fails to start or to become healthy, Dill stops it and keeps it instead of removing it, and the next `up` continues from it. Docker starts a stopped container with restart policy `always` again when its daemon restarts, so a kept one comes back then.

If the new container cannot be created at all, or the process is killed between removing the old container and creating the new one, no container holds the volume. The data is still on the engine under the printed name; mount it by declaring it `external`. The same is true of a network owner's consumers, which are removed before the owner is replaced: if the replacement owner fails, their volumes are named in the error.

A job's container is removed together with its own anonymous volumes.

### Mounts, ports and health checks

`mounts` is a `Listing` of `VolumeMount`, `BindMount` and `TmpfsMount` objects (targets must be distinct absolute container paths other than `/`):

```pkl
mounts {
  new VolumeMount { volume = "db-data"; target = "/var/lib/postgresql/data" }
  new BindMount { source = "/srv/conf"; target = "/conf"; readOnly = true }   // absolute host path
  new BindMount { source = "./init"; target = "/docker-entrypoint-initdb.d" }  // relative to the config file
  new TmpfsMount { target = "/tmp" }
}
ports {
  new Port { target = 5432; published = 5432; hostIp = "127.0.0.1" }  // protocol "tcp" | "udp" | "sctp"
  new Port { target = 8080 }                                          // container-only
}
healthcheck {
  test = new ExecTest { argv { "pg_isready"; "-U"; "app" } }  // or new ShellTest { script = "..." } or new NoTest {}
  interval = 10.s
}
dependsOn {
  new Dependency { service = "db" }                           // condition "ready" (default)
  new Dependency { service = "migrate"; condition = "completed" }
}
```

`Port.target` is 1 to 65535; `published` is 0 to 65535 (0 requests a dynamic host port, omitted leaves the port unpublished); `hostIp` needs `published`. Two services may not publish the same host port and protocol on overlapping addresses (an unset, `0.0.0.0` or `::` address overlaps every address); `validate`, `plan` and `up` reject this before any engine call. Health check durations are at least 1 ms and `retries` at least 1. The string forms (`"8080:80"`, `"data:/data:ro"`, `test = "cmd"`, string `dependsOn` entries) are not accepted. To reuse a pre-existing or shared volume (for example one Compose created as `<project>_pg-data`), declare it external and mount it by key:

```pkl
volumes { ["pg-data"] { ownership = "external"; name = "myproject_pg-data" } }
// ... in the service:
mounts { new VolumeMount { volume = "pg-data"; target = "/var/lib/postgresql/data" } }
```

Dill never creates, labels, or removes an external volume. A managed declaration with `name` uses that explicit engine name; Dill creates missing volumes with ownership labels but does not relabel pre-existing volumes.

Named volumes are stack-scoped by default: a managed declaration `["pg-data"] {}`
creates `<stack>_pg-data`. Two stacks declaring the same logical volume get two
independent volumes. `dill teardown` retains stack-labelled named volumes and
reports them as an error: engine APIs cannot safely make an ownership check
atomic with name-based removal. Remove volumes manually after verifying ownership
and ensuring that no other process can replace them. See
[lifecycle failures](docs/lifecycle-failures.md).

`dill volumes` lists the volumes owned by the stack. Legacy and Compose-created
volumes are unlabelled and are left untouched by teardown. If the stack name matches
the Compose project name, the default `<stack>_<volume>` already points at the
existing volume.

### Storage markers

An unmounted NAS leaves an empty folder, and a service would start on it. To
prevent that, write a marker file once, on the storage itself:

```sh
printf nas-photos > /mnt/nas/photos/.dill-storage
```

and expect it on the bind, or on the declaration of a volume:

```pkl
mounts {
  new BindMount {
    source = "/mnt/nas/photos"; target = "/data"
    expect = new StorageMarker { id = "nas-photos" }   // file = ".dill-storage"
  }
}
```

Before it creates or recreates a container, `up` reads the file through the
engine and stops, with nothing changed, if it is missing, different or
unreadable. Jobs with mounts and `snapshot` blocks are checked too. The source must be an
absolute path. `plan` does not check, and adding `expect` recreates nothing.

- It is no guard while a container runs, nor when one is only started or restarted.
  Make the mount a boot dependency of the engine as well.
- The marker shows what is mounted, not the device: a copy of the storage has it too.
- A volume that does not exist yet has no marker, so make and mark it first.
- A restore that empties the folder removes the marker. Leave it out of what
  your command deletes.

### Networks

By default every service joins one implicit per-stack bridge network named after the stack, where other services resolve it by service name. To attach services to several networks, including networks that already exist, declare them in `config.networks` and reference them from `services[].networks`:

```pkl
networks {
  new Network { name = "backend" }                                             // managed: Dill creates <stack>_backend
  new Network { name = "edge"; ownership = "external"; engineName = "proxy" }  // external: must already exist
  new Network { name = "db"; internal = true }                                 // managed, no external connectivity
}
services {
  ["api"] {
    image = "api:1"
    networks = new Listing {
      new NetworkAttachment { network = "backend"; aliases { "api-internal" } }
      new NetworkAttachment { network = "edge"; aliases { "api" } }
    }
  }
}
```

`ownership` is `"managed"` (default) or `"external"`. Managed networks use the bridge driver only, are created with Dill ownership labels and an existing one is reused only if those labels match. External networks must already exist (`engineName` defaults to `name`); a missing one fails `dill plan` and `dill up` before any container is created, and Dill never creates, modifies or deletes it. Managed networks may set `engineName` for a fixed engine name (still created and reused only with matching Dill labels) and `internal = true` (an existing network whose driver or internal flag differs is refused, never recreated). The reserved attachment `network = "default"` joins the implicit stack network (engine name `<stack>`, service name as alias) next to declared networks without declaring it. Services without `networks` keep the implicit stack network, so existing configs plan unchanged. A service attached to more than one network requires Docker or Podman 5+; on Podman 4 it is rejected in `plan`/`up` before any mutation, while a single attachment works. Attachments cannot be combined with `networkMode` or `networkOwner`, and `"host"`/`"none"` modes cannot publish ports. Unknown or duplicate names, non-bridge drivers and the built-in `bridge`, `host`, `none` networks are rejected during validation. IPAM, static addresses, `macvlan`/`ipvlan` and driver options are not supported. See [networks](docs/networks.md).

### Restart policy

`restart` is `"no"` (default), `"always"`, `"on-failure"` or `"unless-stopped"`.
The working-tree schema also accepts a retry limit, only with `"on-failure"`:

```pkl
restart = "on-failure"
restartRetries = 3
```

`restartRetries` is the number of restarts the engine attempts after non-zero
exits. Omitted or `0` means no limit. Changing it recreates the container, and
`plan` shows the change as `restart: on-failure:3` to `on-failure:5`. Docker and
Podman receive the same policy and count, but the delay and backoff between
attempts are engine behavior and are not promised to match.

Readiness does not wait through the retry budget. While `up` or `wait` is
waiting for a service, the first restart it observes after a non-zero exit fails
it as crash-looping, even if retries remain; the engine keeps applying the
policy to the container. A service that is observed ready before it first
crashes is not reported by that command.

A service that has exited and that its restart policy will not start again
(`no`, or `on-failure` after a zero exit) also fails at once. See
[readiness waits](docs/lifecycle-failures.md#readiness-waits).

### Jobs

A job is a one-shot container declared in `DillConfig.jobs`. It runs from a
service's `beforeUp`, `afterUp`, `beforeDown` or `afterDown` hook, or from
`dill job NAME`. See [`examples/lifecycle`](examples/lifecycle/compose.pkl).

```pkl
jobs {
  ["seed"] {
    image = "docker.io/library/busybox:1.36"
    command = List("sh", "-c", "echo seeding")
    trigger = "manual"
    timeout = 5.min
    attempts = 2
  }
}
```

| Field | Default | Meaning |
|---|---|---|
| `trigger` | `"eachDeployment"` | Hooks run the job each time their service is created or replaced. `"manual"` jobs run only when named on `dill job`. |
| `timeout` | none | Longest one attempt may run, in whole seconds. A longer attempt is stopped and has failed, whatever it exits with. |
| `successExitCodes` | `0` | Replace with `= new Listing { 2 }`; `{ 2 }` adds to the default. |
| `attempts` | `1` | 1 to 5. Only a failed attempt is retried. |

A `beforeUp` or `afterJobs` reference to a manual job is a prerequisite: the job
must have succeeded for its current revision, or the deployment refuses before
changing anything and names `dill job NAME`. The revision covers what an attempt
runs: the image ID, `command`, `environment`, `user`, the stack network,
`capDrop`, `noNewPrivileges`, `mounts` (with bind sources as resolved) and
secret grants (name, target, uid, gid and mode). It never covers a secret's value
or what a bind or volume holds, so a changed file alone leaves the revision, and
a manual job's success, as they are. Changing `trigger`, `timeout`, `attempts`,
`successExitCodes`, `pullPolicy`, `dependsOn` or `afterJobs` keeps it. A new
`successExitCodes` list applies to the recorded exit code; a recorded timeout
stays a failure. If the image is not present locally, the prerequisite is not met. Manual jobs cannot be used in
other hooks. A manual job with `dependsOn` needs those services running first, so
start them (`dill up db`), run the job, then deploy the rest. The image is the
one the local tag points to; with `pullPolicy = "always"`, a newer remote image
is noticed only after `dill job` pulls it.

#### Mounts and secrets

`mounts` and `secrets` are the same as a [service's](#mounts-ports-and-health-checks), with the same
rules: volumes must be declared in `volumes`, relative bind sources resolve
against the config file, targets must be distinct, and secret files are mounted
read-only.

```pkl
jobs {
  ["migrate"] {
    image = "docker.io/library/postgres:17"
    command = List("sh", "-c", "psql -f /sql/schema.sql")
    mounts {
      new BindMount { source = "./sql"; target = "/sql"; readOnly = true }
      new VolumeMount { volume = "state"; target = "/state" }
    }
    secrets { new { name = "db"; target = "/run/secrets/db" } }
  }
}
```

A named volume is created before the job runs, also for `dill job` and down
hooks. A missing secret file or bind source fails before any change: Dill tries
the job's container first, with its image pulled, for every job that the command
runs. A manual job that a hook only requires is not tried. A `down` whose hook
runs a job with secrets needs the secret files.

The engine keeps the record: each job's last container stays, stopped, under the
name `dill-job-<sha256 of stack and job>` with `dill.job-*` labels. It is not a
service, so `ps`, `logs` and `plan` do not list it. Read its output with
`docker logs` or `podman logs`.

| Last attempt | New attempt | Satisfies a manual prerequisite |
|---|---|---|
| succeeded | allowed | yes, for the same revision |
| failed, or stale (finished on an older revision) | allowed | no |
| unknown (no exit code or labels) or created but never started | only `dill job NAME --retry` | no |
| running | refused | no |

`down`, `rm` and `teardown` without service names remove job containers and their
outcomes; `up` never does. See [job failures](docs/lifecycle-failures.md#job-outcomes).

**Known limit:** jobs run only in ordinary CLI execution. Checked operations,
including Brine remote deploys, refuse stacks that declare jobs until
[#42](https://github.com/umayr/dill/issues/42). Jobs do not get the data-left-behind
check: a relative bind source that resolves somewhere else than it did for the
last run, such as under another `BindRoot`, is not noticed, because Dill's
record of a job does not hold its mounts. Also not supported: broker secret
delivery to jobs, command readiness probes, job history in machine results and triggers on a
definition change. `trigger`, `timeout`, `successExitCodes` and `attempts` need
package 0.23.0 or newer.

### Stop behavior, ulimits, sysctls, terminal, shared memory and DNS

```pkl
stopSignal = "SIGINT"
stopGracePeriod = 1.min
ulimits {
  ["nofile"] = new Ulimit { soft = 1024; hard = 65535 }
  ["memlock"] = -1
}
sysctls { ["net.core.somaxconn"] = "1024" }
tty = true
stdinOpen = true
shmSize = 256.mib
dns { "10.0.0.53" }
dnsSearch { "lab.example" }
dnsOptions { "ndots:2" }
```

`stopGracePeriod` is whole seconds; a single `ulimits` number sets the soft and
hard limit, and `-1` is unlimited. Only namespaced sysctls are accepted, and DNS
settings and `net.*` sysctls cannot be combined with `networkMode = "host"` or
`networkOwner`. See [adapter capabilities](docs/capabilities.md) for what each
engine reports to `plan`.

### Resource limits

The working-tree schema supports per-service resource limits on Docker and
Podman (see `examples/basic/compose.pkl`):

```pkl
memLimit = 512.mib
memReservation = 128.mib
cpus = 0.5
cpuShares = 512
pidsLimit = 100
cpuset { 0; 2; new CpuRange { first = 4; last = 7 } }  // "0,2,4-7"
```

Fields are strictly typed and invalid values fail at evaluation. Memory uses
Pkl `DataSize` (`512.mib`, `1.5.gib`): `memLimit` is at least 6 MiB,
`memReservation` is positive and not above `memLimit`. `cpus` is a number of
cores of at least 0.01, rounded down to 0.00001-core quota precision.
`cpuShares` is 2 to 262144. `pidsLimit` is a positive number, or `-1` for
unlimited. `cpuset` lists CPU numbers and `CpuRange` values; Dill sorts and
merges them into the engine form. Omit a field to defer to the engine default.
Earlier string forms such as `"512m"` and `cpus = "0.5"` are no longer accepted.

`capAdd` takes distinct capability names without the `CAP_` prefix (see the
`Capability` type in `dill.pkl`). `devices` takes `Device` objects with a
`hostPath` under `/dev/`, an optional `containerPath` and `permissions` (`r`,
`w`, `m` or a combination; default `rwm`); Podman rejects devices.

Security fields (Services; Jobs take `capDrop` and `noNewPrivileges`):

```pkl
capDrop { "ALL" }                  // capabilities to drop, or "ALL"
capAdd { "NET_ADMIN" }             // added back after capDrop is applied
noNewPrivileges = true             // the engine's no-new-privileges option
pidMode = "host"                   // host PID namespace; needs --allow-privileged
```

`capDrop` takes distinct capability names (the same names as `capAdd`) or `"ALL"`.
`capDrop { "ALL" }` with a `capAdd` list is valid, as on both engines; a specific
capability in both lists is an error at evaluation. `noNewPrivileges` maps to the
`no-new-privileges` security option and is read back from the inspected security
options. There is deliberately no generic `securityOpt` field. `pidMode` accepts
only `"host"`; omit it for the engine's private PID namespace. Removing any of
these replaces the container. `capDrop` and `noNewPrivileges` are not available
to disposable or broker profiles.

Process, filesystem and logging fields:

```pkl
readOnlyRootFilesystem = true
hostname = "web-1.lan"                    // container hostname; omit for the engine's ID-based one
groupAdd { 65532; "video" }               // numeric IDs or group names
platform = "linux/arm64"
workingDir = "/app"
extraHosts { new ExtraHost { hostname = "db.internal"; address = "10.0.0.5" } }  // or "host-gateway"
logging = new JsonFileLogging { maxSize = 10.mib; maxFile = 3; compress = true }
mounts { new TmpfsMount { target = "/run"; size = 64.mib; mode = 0o1777; noexec = false } }
mounts { new BindMount { source = "/"; target = "/host"; readOnly = true; propagation = "rslave" } }
```

`propagation` on a `BindMount` is one of `"private"`, `"rprivate"`, `"shared"`,
`"rshared"`, `"slave"` or `"rslave"`; omit it for the engine default, `rprivate`
(declaring `"rprivate"` is the same service and does not change its hash). The
`shared` and `slave` modes need the host source to be on a shared mount, and
rootless Podman may not support them: when the engine rejects the mount, `up`
fails with an error that names the propagation, and Dill never retries without
it. Propagation does not need `--allow-privileged`: it only lets mounts made
later under the source appear in the container, which a plain bind of the same
path already exposes read-only (the `/:/host:ro,rslave` pattern of cAdvisor and
node-exporter). `hostname` takes dot-separated RFC 1123 labels, at most 64
characters in total (the Linux limit), and cannot be combined with
`networkMode = "host"` or `networkOwner`, which share another hostname. `plan`
compares `hostname` only when it is declared, because engines report the
container ID prefix otherwise, and shows a propagation change as a change to the
bind's `volume.<target>` entry.

`logging` is `JsonFileLogging`, `LocalLogging`, `JournaldLogging` or `NoLogging`;
`maxFile` and `compress` need `maxSize`. Podman supports `json-file` (with
`maxSize` only), `journald` and `none`, and rejects `local`, `maxFile` and
`compress` before anything is created. `platform` is used to pull and create,
and `plan` compares the image's OS and architecture (Podman does not report an
image variant). Tmpfs mounts take `size`, `mode` and the `noexec`, `nosuid` and
`nodev` flags, which default to true as on both engines; Dill always sets them
explicitly. Fields you omit defer to the engine or image; removing one replaces
the container. See [capabilities](docs/capabilities.md).

`plan` compares explicitly configured limits with the engine's inspected values.
**Podman 4.x limitation:** `podman update` can change runtime cgroups without
updating the OCI spec returned by `inspect`, so those updates may be invisible to
Dill. Use a newer Podman release for live-update drift detection; Podman 5.8.2
was verified locally. Config-file changes still trigger recreation through the
configuration hash on either version.

## Why Dill?
- **Type Safety:** Catch invalid ports or misspelled parameters in your IDE.
- **Programmability:** Use loops, conditionals, and variables to build complex architectures.
- **Engine Agnostic:** Deploy securely with Podman's daemonless architecture, or fallback to Docker when needed.
- **DAG startup:** `dependsOn` is a `Listing<Dependency>`. The default condition `"ready"` waits for the dependency’s health check if configured, otherwise for running; a declared `NoTest` disables health checking (including the image’s) and counts as not configured, here and for `dill wait` and job prerequisites. To choose per edge, use `dependsOn { new Dependency { service = "db"; condition = "healthy" }; new Dependency { service = "migration"; condition = "completed" } }`. The `DependencyCondition` enum is `"ready" | "started" | "healthy" | "completed"`. `started` releases after a successful container start; `healthy` waits for the health status of an enabled check: the declared `healthcheck`, or without one the image’s `HEALTHCHECK` (Compose `service_healthy`). A declared check always wins, and `NoTest` never satisfies `healthy`. For an image check, `up`, `start` and `restart` verify it before any container is stopped, removed or created, pulling a missing image first as `pullPolicy` allows, and refuse the run if there is none; `plan` and `validate` do not check it. The default `ready` does not use image checks. Podman images must be in Docker format to carry a `HEALTHCHECK` (OCI images cannot). Completion requires a non-restarting service and a known zero exit status. A failed or unknown exit cannot release the dependent; ordinary repeat `up` does not rerun an unchanged completed migration. These explicit conditions are for ordinary service deployments, not checked remote execution or lifecycle-job dependencies.
- **Bounded parallel start:** `up`, `start` and `restart` act on services with no dependency between them concurrently, at most 4 at a time (inspect, pull, create and start). Waiting for dependencies, readiness or completion does not count, so more than 4 services can be starting up at once: a service may need a later one before it becomes healthy. Time spent queued counts against `--timeout`. The separate two-pull limit still applies. A failed deployment removes what it created, dependents first. Checked (journaled) `up`, `start`, `restart`, `stop` and `down` follow the same order: dependents are stopped and removed first, prerequisites started first, and a failed stop or removal retains its prerequisites. Ordering never changes which resources a checked operation acts on; that stays the exact compared set, with identity rechecked before each action, and resources with no service in the config go last. A saved update stops and removes all its replaced containers, dependents first, then starts the new ones, prerequisites first. Every identity is checked before the first stop; a failed start leaves the services not yet started removed, and the outcome is failed. Deferred: a configurable limit and parallel stop and removal (these are serial).
- **Image-aware updates:** `pullPolicy: always` pulls before planning and recreates only when the image ID actually changed.
