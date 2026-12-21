# Compose importer compatibility gaps

The importer is offline and fail-closed. It does not inspect images, engines or
the target environment. See the [Compose specification](https://compose-spec.github.io/compose-spec/spec.html)
for source semantics.

## Output forms

The generated Pkl uses the typed object forms of the Dill schema: `new Port { target = 80; published = 8080; hostIp = "127.0.0.1"; protocol = "udp" }` (`protocol` only when not TCP), `new BindMount { source = ...; target = ...; readOnly = ... }`, `new VolumeMount { volume = ...; target = ...; readOnly = ... }` for a declared top-level volume, `new Dependency { service = ...; condition = ... }`, and a health check `test` of `new ExecTest { argv { ... } }` (`CMD`) or `new ShellTest { script = ... }` (`CMD-SHELL` and shell strings). Services use `mounts`, not `volumes`. Dill's Pkl constraints apply: a mount target of `/`, duplicate mount targets, a health check duration under 1 ms or a mount source that is not a canonical absolute path fail the import.

## Dependencies

| Compose `depends_on` | Generated Dill condition |
|---|---|
| Short list, or long form with `service_started` | `started`, even if the prerequisite declares a health check |
| `service_healthy` | `healthy`; needs an enabled health check from the project or, without one, from the image (verified at deployment, before any container changes) |
| `service_completed_successfully` | `completed`; requires a non-restarting service and a known zero exit |

Long entries must specify a condition. `required: false` emits an optional edge. A missing optional prerequisite warns; an observed failing application condition releases the optional consumer but `up` returns a partial failure. Ownership, inspection and global deadlines remain hard failures. Cycles (including optional edges) and duplicate edges are errors. `restart: true` becomes `onReplace = "restart"`, with a comment in the output: Compose also restarts the dependent on `docker compose restart` of the dependency, while Dill acts only when `up` replaces the dependency (`dill restart` leaves dependents alone). On the edge to a `network_mode: service:` owner it becomes `onReplace = "recreate"`, which such an edge always has. The importer accepts an explicit healthcheck
`test` (shell string, `CMD` arguments, or one `CMD-SHELL` command), optional
positive `interval`, `timeout`, `start_period` and positive decimal `retries`.
It cannot verify image-only probes: a `service_healthy` edge to a service without a healthcheck imports, and `up` refuses it if the image defines none. Completion prerequisites must still use restart policy `"no"`. These are ordinary service edges, not lifecycle jobs or a new
checked remote execution contract.

One-shot jobs differ on repeat deployments. `docker compose up` starts an exited
job again every time; `dill up` does not rerun a completed job whose
configuration is unchanged. If a job must run on each deployment (a migration
for a mutable image tag, a permissions fix), the import alone does not do that.

With a valid project, ordinary `down`, `teardown`, `rm`, `stop` and the stop
phase of `restart` use dependent-first order among targeted containers, matched
by their configured names (`down`, `teardown` and `rm` also recognise renamed
containers by their service label). Naming services never adds
unselected services to the removal. A failed dependent blocks its selected
prerequisites; unrelated branches may still be cleaned up. There are no known
edges for undeclared inventory or for label-only cleanup without a project.
Immutable-ID ownership checks, confirmation and data retention still apply.

## Project name and container names

A top-level `name:` maps to `config.name` (the Dill stack name). It must be a literal string; interpolation is rejected. With `name:` set, Dill's `<stack>_<key>` volume and network names match Compose's `<project>_<key>`. Without it Dill derives a stack name from the config file path.

Service `container_name:` maps to `containerName`. It must be a literal engine-safe name; interpolation is rejected, and duplicates are reported by Dill's runtime validation.

## Named volumes

Top-level `volumes:` declarations are imported:

| Compose | Generated Dill |
|---|---|
| `data:`, `data: null` or `data: {}` | managed volume (`<stack>_data`, Dill ownership labels) |
| `data: {name: x}` | managed volume with `name = "x"` |
| `data: {driver: local, driver_opts: {...}, labels: {...}}` | managed volume with `driver`, `driverOptions`, `labels` (`labels` may also be a list of `k=v`; `dill.*` keys are rejected) |
| `data: {external: true}` | external volume named `data` |
| `data: {external: true, name: x}` | external volume named `x` |

`external` combined with `driver`, `driver_opts` or `labels` is an error; `external: false` is treated as managed. Values must be literal strings. Mount `data:/path[:ro|rw]` or use `type: volume` with source, target and optional boolean `read_only`; the source must be declared at top level. Unnamed volumes, custom copy-up behavior and other mount flags are rejected. Dill never creates a missing external volume or deletes one on down.

A plain managed volume (`key: {}` or `key: null`) has the same engine name as Compose's (`<project>_<key>`) when `name:` is set. If Compose already created it, `dill up` mounts the existing volume and its data without adding Dill labels, and teardown retains it as unowned. A managed volume with a fixed `name`, `driver`, `driver_opts` or `labels` is reused only when its Dill ownership labels and settings match; otherwise `dill up` stops with "ownership or labels differ; retained". To mark a Compose volume as shared rather than stack-scoped, declare it `ownership = "external"` with `name = "<project>_<key>"`.

`dill-import compose --compose-project NAME --pin-volumes` does this for every Compose-managed volume: each becomes `ownership = "external"` with its explicit `name:` or `<project>_<key>` (Compose's rule; the project defaults to the top-level `name:` and is required otherwise). `driver`, `driver_opts` and `labels` are dropped because external volumes cannot set them, and a comment on the declaration says so. The names are computed, not inspected; `dill cutover` verifies them against the engine. See [Compose-to-Dill cutover](cutover.md).

## Networks

Service `networks:` as a list (`[back, shared]`) or a mapping (`back: {aliases: [db]}`; a null value means no aliases) maps to `networks = new Listing { new NetworkAttachment { ... } }`. Top-level `networks:` maps to `config.networks`:

| Compose | Generated Dill |
|---|---|
| `shared: {external: true}` | external network named `shared` |
| `shared: {external: true, name: lab-shared}` | external network, `engineName = "lab-shared"` |
| `back:`, `back: {}` or `back: {driver: bridge}` | managed bridge network (`<stack>_back`; matches Compose's `<project>_back` when `name:` is set) |
| `back: {name: authelia}` | managed network with `engineName = "authelia"` (fixed name, Dill ownership labels) |
| `back: {internal: true}` | managed network with `internal = true` |
| `default:` or `default: {}` | the implicit stack network; not emitted. `default` with any key (`external`, `name`, `driver`, `internal`, ...) is an error |

Every service reference must name a declared top-level network; `default` is always a valid reference and maps to the reserved attachment `network = "default"` (Dill's implicit stack network, engine name `<stack>`); a service that lists no `networks` joins that network as before. `network_mode: host` and `none` map to `networkMode` and are errors together with `ports` or `networks`. Aliases are explicit strings; the service name resolves on managed networks automatically and on external networks only if listed. `ipam`, `driver_opts`, `labels`, `attachable`, `enable_ipv6`, non-bridge drivers, `external` combined with `driver` or `internal`, per-network `ipv4_address`, `priority` and other attachment options, interpolation, and `networks` combined with `network_mode` are errors. Docker/Podman built-in networks (`bridge`, `host`, `none`) cannot be declared external. Compose project-name prefixing is not inferred: check the engine network names in `dill plan`.

## Interpolation

The importer never reads a `.env` file or resolves a value. It translates Compose interpolation into Pkl that reads the evaluation environment with `read("env:NAME")`. Supply values at deploy time with `dill --env-file secrets.env plan` (or `up`), which loads variables missing from the process environment before evaluating, or through the process environment. Dill does not read Compose's implicit `.env`.

Supported in `image`, `environment` values, `command`/`entrypoint` items, `healthcheck.test`, label values and `user`:

| Compose | Generated Pkl | Unset | Empty |
|---|---|---|---|
| `${V}`, `$V` | `read("env:V")` | evaluation fails naming `env:V` | empty string |
| `${V:?msg}` | `let` form that calls `throw("required variable V is missing a value: msg")` | fails with that message | fails the same way |
| `${V?msg}` | `(read?("env:V") ?? throw("..."))` | fails as above | empty string |
| `${V:-d}` | `let` form yielding `d` when null or empty | `d` | `d` |
| `${V-d}` | `(read?("env:V") ?? "d")` | `d` | empty string |
| `${V:+a}`, `${V+a}` | `a` when set (and non-empty for `:+`), else empty string | empty string | `:+` empty string, `+` `a` |
| `$$` | a literal dollar sign, everywhere | | |

Inside longer strings the expression is embedded with Pkl string interpolation: `-U ${PG_USR}` becomes `"-U \(read("env:PG_USR"))"`. Defaults and alternatives may nest other interpolations up to four levels; error messages must be literal text. As in Compose, a dollar sign not followed by `$`, a name or `{` is literal (`grep -q '^ok$'`, `$1`). Inside `${...}`, an invalid name, an unterminated brace, or any other form (`${V:=x}`, `${V/a/b}`) is an error with the YAML line. `$$` reaches the container as `$`, so `$${PORT}` in a healthcheck is the literal `${PORT}` for the container's shell.

Differences from Compose:

- `${V}` and `$V` are required. Compose substitutes an empty string with a warning; Dill fails evaluation before any engine access.
- `:?` and `?` messages are embedded in the generated Pkl, so they must not be secret.
- Ports, mounts, durations, `restart`, `network_mode`, network and volume names, aliases and every mapping key (service, environment and label keys included) reject dollar signs entirely, because they are parsed into typed values at import time.
- Import-time validation uses a placeholder for each variable. A value that evaluates to something invalid (for example an empty image) fails when the configuration is evaluated and planned, not at import.
- The restricted private and machine evaluation modes run Pkl without the process environment, so interpolated configurations need the ordinary evaluator.

Exposure: values come from the evaluation environment, not the generated file. Evaluation errors name the missing variable and never print other variables' values. `dill plan` and `diff` never print environment values (every value shows as `[redacted]`); command arguments and labels are shown. Containers carry the resolved environment, so `inspect` shows it, as with Compose and Portainer. Dill adds no other redaction for interpolated values.

## Service fields

`environment` and `labels` may be mappings or lists of `KEY=value` strings. Entries split on the first `=` (`A=b=c` is `b=c`; `A=` is an empty string), keys are literal, and values are interpolated exactly as in the mapping form. A bare `KEY` (Compose would pass the host variable through), non-string items, duplicate keys and `dill.`-prefixed label keys are errors.

## Resources, devices, capabilities and privileges

These fields are typed in the schema, so values must be literal: `$` and interpolation are rejected.

| Compose | Generated Dill |
|---|---|
| `mem_limit`, `mem_reservation` | `memLimit`, `memReservation` as exact byte sizes |
| `cpus` | `cpus` (number, or numeric string) |
| `cpu_shares` | `cpuShares` |
| `cpuset: "0-3,5"` | `cpuset { new CpuRange { first = 0; last = 3 }; 5 }`, source order preserved |
| `pids_limit` | `pidsLimit` |
| `init`, `privileged` | `init`, `privileged` (`privileged: false` is omitted) |
| `cap_add: [NET_ADMIN]` | `capAdd { "NET_ADMIN" }` |
| `cap_drop: [ALL, NET_RAW]` | `capDrop { "ALL"; "NET_RAW" }` (`CAP_` prefix removed, upper-cased) |
| `security_opt: [no-new-privileges]` or `["no-new-privileges:true"]` | `noNewPrivileges = true` |
| `pid: host` | `pidMode = "host"` (needs `--allow-privileged` at deploy time, like `privileged`) |
| `devices: ["/dev/dri:/dev/dri"]` | `devices { new Device { hostPath = "/dev/dri" } }` |

Normalizations:

- Memory sizes use Compose's binary, case-insensitive units (`b`, `k`, `m`, `g`, `t`, `p`, optionally followed by `b` or `ib`) or a plain byte count. The result is rendered in the largest exact unit: `1.5g` becomes `1536.mib`, `1g` becomes `1.gib`, an odd count becomes `N.b`.
- `cpus` is rendered as a plain decimal (`6.0` becomes `6`).
- Capability names lose a leading `CAP_` and are upper-cased.
- Devices set `containerPath` only when it differs from the host path and `permissions` only when not `rwm`. Permissions are put in the order `r`, `w`, `m` (`mrw` becomes `rwm`, `wr` becomes `rw`).

`cap_drop` may contain `ALL`; a capability in both `cap_add` and `cap_drop` is rejected. `security_opt` accepts only `no-new-privileges` and `no-new-privileges:true`: any other option (seccomp, apparmor, label, `no-new-privileges:false`) is an error, because Dill has no generic security-option field and never drops one silently. `pid` accepts only `host`; `service:` and `container:` modes are errors.

Rejected: zero, negative, fractional-byte or oversize memory; `mem_limit` below 6 MiB; `mem_reservation` above `mem_limit`; `cpus` below 0.01 or in exponent form; `cpu_shares` outside 2 to 262144; `pids_limit: 0` (Compose treats it as unset, so omit it; use `-1` for unlimited) or below -1; empty, malformed or descending `cpuset`; `cap_add: [ALL]`, unknown or duplicate capabilities (after normalization); devices that are CDI names, relative, not under `/dev/`, not normalized, with repeated or unknown permission letters, more than three parts, or a duplicate container path; empty lists; non-boolean `init` and `privileged`.

The importer translates `privileged: true` and the dangerous capabilities (`SYS_ADMIN`, `SYS_MODULE`, `SYS_RAWIO`, `SYS_PTRACE`, `BPF`, `PERFMON`, `MAC_ADMIN`, `DAC_READ_SEARCH`) without gating them. They are refused at deploy time unless you run `dill up --allow-privileged` against a verified local engine socket.

## Process, filesystem and logging fields

These fields are typed in the schema, so values must be literal (`$` and interpolation are rejected), except words inside a quoted shell-form `command` (below).

| Compose | Generated Dill |
|---|---|
| `read_only: true` or `false` | `readOnlyRootFilesystem` |
| `group_add: ['65532', video]` | `groupAdd { 65532; "video" }`: all-digit entries (YAML integers or strings) are numeric IDs up to 4294967295, anything else must be a valid group name (at most 32 characters, starting with a letter or `_`, no `$`) |
| `platform: linux/arm/v7` | `platform`; one of `linux/amd64`, `linux/arm64`, `linux/arm/v7`, `linux/arm/v6`, `linux/386`, `linux/ppc64le`, `linux/s390x`, `linux/riscv64` |
| `working_dir: /app` | `workingDir`; a canonical absolute path (no trailing slash, `.` or `..`) |
| `hostname: web-1.lan` | `hostname`; RFC 1123 labels, at most 64 characters, no interpolation. An error with `network_mode: host` or `service:` |
| `extra_hosts: ["db:10.0.0.1", "db=[::1]"]` or `{db: 10.0.0.1}` | `extraHosts { new ExtraHost { hostname = "db"; address = "10.0.0.1" } }`; the entry splits at the first `:` or `=`, IPv6 may be bracketed, `host-gateway` is allowed, host names are lower-cased and IPv6 addresses written canonically. A mapping value must be one string |
| `logging: {driver: json-file, options: {max-size: 10m, max-file: "3", compress: "true"}}` | `logging = new JsonFileLogging { maxSize = 10.mb; maxFile = 3; compress = true }` |
| `tmpfs: /run` or `tmpfs: [/run:size=64m,mode=1777,exec]` | `new TmpfsMount { target = "/run"; size = 64.mib; mode = 0o1777; noexec = false }` in `mounts` |

Logging: `driver` is required and must be `json-file`, `local`, `journald` or `none`. Options exist only for `json-file` and `local`: `max-size` (Docker size syntax with decimal units, so `10m` is 10 000 000 bytes and renders as `10.mb`), `max-file` (1 to 1000, string or integer) and `compress` (`"true"` or `"false"`). `max-file` and `compress` need `max-size`. Any other driver or option is an error.

Tmpfs: the service-level `tmpfs:` (a string or a list) takes `/path[:options]`. Options are `rw` (the default), `noexec`, `nosuid`, `nodev`, `exec`, `suid`, `dev`, `size=N` (bytes, or a `k`, `m` or `g` suffix with binary units) and `mode=OCTAL` (at most 7777). Both engines mount tmpfs `noexec`, `nosuid` and `nodev` unless told otherwise, so the schema flags default to true and `exec`, `suid` and `dev` turn them off. `ro`, unknown options, repeated or conflicting options, and a target that collides with another mount are errors.

Shell-form `command`: a string is split into arguments the way Compose does, with no shell. Whitespace separates words and single quotes are literal. Outside single quotes, including inside double quotes, a backslash escapes the next character: `\n` is a newline, `\t` is a tab, and any other character stands for itself (`\q` is `q`). Unbalanced quotes, an unquoted `;`, `&`, `|`, `<`, `>`, `(`, `)` or backquote, a trailing backslash, an empty command and an empty first word are errors with a hint to use the list form. Compose interpolates before it splits, so `${VAR}` is accepted only inside quotes; an unquoted reference is an error because a value with spaces would become several arguments in Compose. Inside quotes the value is kept as one argument; Compose splits the substituted text, so a value that contains quotes or backslashes differs (see [Deferred](#deferred)). `entrypoint` still takes only a list.

## Stop behavior, ulimits, sysctls, terminal, shared memory and DNS

These fields are typed in the schema, so values must be literal (`$` and interpolation are rejected).

| Compose | Generated Dill |
|---|---|
| `stop_signal: SIGINT` or `int` | `stopSignal`; a Linux signal name, written as `SIG...` |
| `stop_grace_period: 1m30s` | `stopGracePeriod = 90.s`; whole seconds only |
| `ulimits: {nofile: {soft: 1024, hard: 2048}, nproc: 100}` | `ulimits`; `-1` is unlimited |
| `sysctls: {net.core.somaxconn: 1024}` or `[key=value]` | `sysctls` with string values |
| `tty`, `stdin_open` | `tty`, `stdinOpen` (`false` is omitted) |
| `shm_size: 256m` | `shmSize = 256.mib`, with the same size units as `mem_limit` |
| `dns`, `dns_search`, `dns_opt` (string or list) | `dns`, `dnsSearch`, `dnsOptions` |

Rejected: unknown signal or ulimit names, a soft limit above the hard limit, sysctls outside `net.*`, `kernel.shm*`, `kernel.msg*`, `kernel.sem` and `fs.mqueue.*`, sub-second or negative grace periods, DNS servers that are not IP addresses, empty lists, duplicates, and DNS settings or `net.*` sysctls with `network_mode: host` or `service:`.

## Bind mounts

Service `volumes` (emitted as `mounts`) accept the long form (`type: bind` with `bind: {create_host_path: false}`) and the short form `/host/path:/container/path[:ro|rw]`. Source and target must be canonical absolute paths, except that trailing slashes are removed first (`/var/lib/docker/` becomes `/var/lib/docker`; `/` stays); relative (`./x`, `../x`), `~` and `$` sources are errors. The short-form mode is `ro`, `rw`, a propagation mode (`private`, `rprivate`, `shared`, `rshared`, `slave` or `rslave`) or a comma list of one of each (`ro,rslave`), which maps to `readOnly` and `propagation`; the long form takes `bind.propagation`. `z`, `Z`, `nocopy`, other options, a repeated `ro`/`rw` or propagation and more than three `:`-separated parts are rejected as unsupported mount options. `shared` and `slave` modes need the host source on a shared mount; see [capabilities](capabilities.md). A source that is not absolute and names a declared volume is a named volume (see above).

Create-host-path difference: Compose creates a missing host directory for the short form (and for the long form unless `create_host_path: false`). Dill's engine bind mounts never create the source, so a missing host path makes `dill up` fail instead of creating an empty directory. The short form is accepted without extra settings because that is the safe direction.

Use non-empty argument lists for `command` and `entrypoint`; an `entrypoint` without a `command` is accepted and runs with no arguments: Compose, Docker and Podman all reset the image `CMD` when the entrypoint is overridden, and Dill sends no command in that case. A shell-form `command` string is split into arguments (see above); a shell-form `entrypoint` and explicit empty overrides are not translated. String-to-string label mappings (or `key=value` lists), string `user`, and `restart` values `no`, `always`, `on-failure`, and `unless-stopped` are supported. `on-failure:N` with a non-negative integer `N` becomes `restart = "on-failure"` and `restartRetries = N`; a count on any other policy is an error (see [restart policy](../README.md#restart-policy)). The Swarm `deploy.restart_policy` block is not translated. Quote numeric user IDs and label values.

## Rejected on purpose

The importer fails, with the line (and the key, except for unknown keys: diagnostics never echo input text), instead of approximating these. `cmd/dill-import/rejections_test.go` pins each one, together with the neighbours that do import.

| Compose | Why it fails | Imports instead |
|---|---|---|
| `network_mode: container:<name>`, or `service:<x>` where `x` is undeclared, the service itself, or itself a `service:` consumer | A namespace can only belong to one other service in this file, and Dill does not chain them | `network_mode: service:<x>` for a service `x` that owns its network (a VPN sidecar) becomes `networkOwner` |
| `service:` consumer with `ports`, `networks`, `hostname`, `extra_hosts`, `dns`, `dns_search` or `dns_opt` | The owner holds the namespace, so the consumer cannot set it | Set these on the owner |
| `service:` consumer that is privileged or adds a dangerous capability | Dill will not run one in another service's namespace | `cap_add: [NET_ADMIN]` |
| `service:` owner with `network_mode: host` or `none`, or privileged | Dill will not share those namespaces | An owner with `cap_add: [NET_ADMIN]` |
| `service:` consumer that depends on its owner with `service_completed_successfully` or `required: false` | A namespace needs a running, required owner | `service_started` or `service_healthy` |
| `service_completed_successfully` on a service with `restart` other than `no` | A job that restarts never completes | A prerequisite with `restart: "no"` (or none: Compose's default) |
| `depends_on` an undeclared service or the service itself | | |
| `deploy`, `scale`, `profiles` and other unknown service keys | There is no equivalent, so ignoring them would change what runs | |
| `entrypoint: ""`, `[]` or `null`, or a shell-string `entrypoint` | Dill cannot reset an image entrypoint or split a string for it | A non-empty list. An entrypoint alone also resets the image `CMD` |
| `command: ""` or `[]` | An empty command cannot be told apart from a reset | A non-empty list or a shell-form string |
| Shell-form `command` with an operator, unbalanced quotes or an unquoted `${VAR}` | Compose runs no shell and splits after interpolation | The list form, or the variable inside quotes |

Builds, YAML aliases and anchors, unknown fields and other unsupported syntax
remain errors. Diagnostics intentionally omit input values; generated output
can contain secrets and should be protected accordingly.

## Deferred

Not translated yet. All of these fail the import unless noted:

- `build`, `env_file`, `secrets`, `configs`, `extends`, `include`, `x-` fields,
  YAML anchors, aliases and merges.
- `profiles`, `deploy`, `scale`, `post_start`, `pre_stop`.
- `expose`, `links`, `volumes_from`, `mac_address`.
- Port ranges, unpublished (`"80"`) and IPv6 host ports; static addresses and
  other per-network options.
- A shell-string `entrypoint`, resetting an image `entrypoint` or `command`, and
  `healthcheck.disable` or `start_interval`.

Two differences import without an error:

- A completed one-shot job is not rerun by a later `dill up` (see
  [Dependencies](#dependencies)).
- An interpolated value inside a quoted shell-form `command` stays one argument.
  Compose splits after substituting, so a value containing quotes or backslashes
  gives different arguments there.
