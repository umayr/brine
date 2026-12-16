# Current adapter capabilities

`dill caps --engine docker` (or `podman`) emits a JSON snapshot of
known **adapter-level** limits without contacting a host. `devices` and
`unpublishedPorts` indicate whether that representation is passed through;
`networkModes` lists Podman explicit modes accepted by preflight; `logDrivers` and
`logRotation` list the accepted `logging` drivers and whether `maxFile` and
`compress` are accepted. For Docker a
null list means engine-native modes, not a guarantee that a particular mode or
host supports them. This is a small current-schema discovery surface, **not**
the future versioned operation protocol (#19), target preflight (#40), policy,
or a promise that all remaining schema fields work on every host. Unknown
engines fail. Capability checks run for selected services before engine opening,
pulls, orphan removals, networks, volumes, or containers; the Podman adapter
also checks direct `StartService` calls. Validation of an unselected service is
still performed by the existing full-config validator.

## Engine parity

A declared field behaves the same on both engines, is rejected before any
mutation, or has a comparison limit listed here. Details are in the
[field table](#field-table).

**Supported on both:** everything in the field table that is not listed in the
next two groups.

**Rejected before mutation:**

| Request | Rejected on |
| --- | --- |
| `devices`, unpublished ports, `networkMode = "bridge"` | Podman |
| `local` log driver, logging `maxFile` and `compress` | Podman |
| more than one network attachment on one service | Podman before 5 (at `plan` and `up`) |
| broker targets on Podman | any major version other than 5 |

**Known comparison limits (Podman).** Its API does not report these. An
unchanged container stays a no-op; a change in the configuration is still
planned, as `config_hash`, but a difference made outside Dill is not seen.

| Value | What Podman reports |
| --- | --- |
| `platform` variant (`linux/arm/v6`, `v7`) | image OS and architecture only. `pullPolicy = "missing"` also accepts a local image of another ARM variant |
| `logging` `maxSize` | the size rounded to four digits (`10.49MB`); a change above the rounding is shown as `logging` |
| `capDrop` | effective capability sets: a drop of a non-default capability changes nothing, and privileged containers or images labelled `io.containers.capabilities` cannot be compared |
| `sysctls` | nothing |

**Deferred:** the versioned operation protocol (#19), target preflight (#40),
the remaining cross-engine conformance (#18; see
[current conformance](design/conformance-current.md)), and durable
`unknown` outcomes for cancelled operations (#42). CI runs Podman 4.9 only, so
behaviour that needs Podman 5 has unit tests but no real-engine run.

## Cancellation

For the ordinary commands; checked `operation` requests report their own
outcomes.

| Command | Deadline | SIGINT or SIGTERM sent to Dill | What is left |
| --- | --- | --- | --- |
| `up` | `--timeout` | handled | exit 1; containers this run created are removed |
| `start`, `restart` | `--timeout` (starting and readiness; not the stop before a restart) | ends Dill | existing containers are kept; a `restart` can leave them stopped. Run `start` |
| `stop`, `down` and other removals | none | ends Dill | unknown: the engine may finish the request already sent. Check `ps`; running the command again is safe |
| `exec`, `top`, `cp` | none | passed to the engine client; exit 1 | no client process is left. A process started in the container may keep running, and a `cp` may be partial |
| `logs` | none | ends Dill | read-only |

## Field table

| Current schema field | Docker / Podman adapter behavior | Evidence and limits |
| --- | --- | --- |
| image, pullPolicy, containerName | Both use image/name; pull handled by lifecycle | Registry auth and preparation are separate work; engine/host failures remain possible |
| environment, labels, command, user, restart, restartRetries | Both forward values; restart delay and backoff are engine behavior and are not promised to match | Engine defaults and inherited image configuration can differ; inspect is not proof of all behavior |
| ports | Both support published mappings | Podman rejects target-only/unpublished ports before mutation; Docker supports them. Host availability is not preflighted |
| mounts | Both map bind, declared named and tmpfs mounts | Host filesystem/permissions and volume-driver behavior are target-dependent |
| networkMode | Empty uses stack bridge and service alias on both; `"bridge"`, `"host"` and `"none"` are the only accepted values, and host and none are rejected at load with `ports`, `networks` or `networkOwner` | Podman rejects `"bridge"` (it supports only host and none); Docker passes the mode to the engine. Use `networks` and `networkOwner` instead of `container:` modes |
| networks (declarations and attachments) | Both create managed bridge networks, attach every declared network with aliases at container creation and only inspect external networks | Services with more than one attachment require Podman 5+ (rejected at plan/up on Podman 4); Docker has no such limit. Managed networks support a fixed `engineName`, `internal` (created internal on both engines) and the `default` attachment for the implicit stack network. Bridge driver only; no IPAM, static addresses or macvlan/ipvlan. Missing external networks fail preflight. See [networks](networks.md) |
| devices | Docker forwards host path, destination and permissions | Podman rejects all device requests before mutation; previous warning-and-ignore behavior is removed. Host device access is not guaranteed on Docker |
| healthcheck | Both forward test, retries and durations; a `healthy` edge without a declared check uses the image’s `HEALTHCHECK`, verified before mutation | Image health defaults and runtime readiness remain engine-dependent; default `ready` ignores image checks; Podman needs a Docker-format image to carry one |
| init, capAdd, cpuset | Both forward values | Host privileges and kernel support are not established by discovery. `capAdd` entries SYS_ADMIN, SYS_MODULE, SYS_RAWIO, SYS_PTRACE, BPF, PERFMON, MAC_ADMIN and DAC_READ_SEARCH need `--allow-privileged`, like `privileged = true` |
| memLimit, memReservation, cpus, cpuShares, pidsLimit | Both map normalized resource limits | Quantity precision, host/cgroup behavior and conformance are #8; not certified by this table |
| readOnlyRootFilesystem, groupAdd, workingDir | Docker `ReadonlyRootfs`, `GroupAdd`, `WorkingDir`; Podman `ReadOnlyFilesystem`, `Groups`, `WorkDir` | Inspect and `plan` compare all three (`groupAdd` as a set). Group names are resolved by the engine against the image's `/etc/group` at start. Podman adds no tmpfs to a read-only root filesystem |
| capDrop, noNewPrivileges, pidMode | Docker `HostConfig.CapDrop`, `SecurityOpt: ["no-new-privileges"]`, `PidMode: "host"`; Podman `CapDrop`, `NoNewPrivileges`, host PID namespace. Jobs take `capDrop` and `noNewPrivileges` on both engines | Inspect and `plan` compare `noNewPrivileges` and `pidMode` on both engines. Docker reports `capDrop` as given, so `plan` compares it as a set (without any `CAP_` prefix). Podman reports `capAdd` and `capDrop` as differences from its default capabilities, so there `plan` compares effective sets: the container's bounding set against (defaults − `capDrop`) + `capAdd`, or `capAdd` alone with `ALL`. The defaults are the engine's current ones (from its `containers.conf`), taken from inspect, so changing them shows as drift on containers created earlier. Declaring or removing a drop of a non-default capability changes no capability, so only `config_hash` shows that change; a host that adds the capability is still reported, as `capAdd`. `plan` cannot compare `capDrop` for a privileged container, or for an image with the `io.containers.capabilities` label; only `config_hash` covers those. `pidMode = "host"` needs `--allow-privileged` like `privileged = true`; `capDrop` and `noNewPrivileges` need none. Dropping `ALL` and adding specific capabilities back works as on both engines; a capability in both `capAdd` and `capDrop` is rejected. The privileged gate requires a verified local rootful engine, so rootless Podman cannot deploy `pidMode = "host"`. Disposable and broker profiles reject all three fields |
| BindMount `propagation` | Docker `Mount.BindOptions.Propagation`; Podman bind mount option (`rslave` and so on) | Inspect reads `Mounts[].Propagation` on both engines and `plan` shows a change in the `volume.<target>` entry. Unset is the engine default `rprivate`: Docker reports `rprivate`, Podman may report an empty value, and both read as the default, so an unset propagation never drifts. `shared`, `rshared`, `slave` and `rslave` need the host source on a shared mount (rootless Podman may not support them); an engine that rejects the mount fails the deployment with an error naming the propagation, and Dill does not retry without it. No `--allow-privileged` is needed. Rejected on volume and tmpfs mounts. Disposable and broker profiles reject bind mounts |
| hostname | Docker `Config.Hostname`; Podman `Hostname` (lower-cased) | Inspect reads `Config.Hostname` on both engines. `plan` compares it only when declared, since engines report the container ID prefix when none is set. Rejected with `networkMode = "host"` and `networkOwner`, which share another hostname, and above 64 characters (the Linux limit). Disposable and broker profiles reject it |
| stopSignal, stopGracePeriod | Docker `Config.StopSignal`, `StopTimeout`; Podman `StopSignal`, `StopTimeout`. `stop`, `down` and replacement send no timeout of their own, so the engine waits the container's grace period (10 seconds when unset) | Inspect and `plan` compare both when set. The grace period is whole seconds. A period longer than the command's `--timeout` can end the command before the container has stopped |
| ulimits | Docker `HostConfig.Ulimits`; Podman `Rlimits` | Inspect and `plan` compare the limits the service names. Raising a limit above what the daemon may grant fails at container start; rootless Podman cannot exceed the user's hard limits and replaces `-1` (unlimited) with them |
| sysctls | Docker `HostConfig.Sysctls`; Podman `Sysctl`. Only `net.*`, `kernel.shm*`, `kernel.msg*`, `kernel.sem` and `fs.mqueue.*`; `net.*` is rejected with `networkMode = "host"` and `networkOwner` | Docker: inspect and `plan` compare the named values. Podman does not report sysctls, so `plan` there detects a change only through the configuration hash (`config_hash`). A parameter the host kernel does not namespace or allow fails at container start |
| tty, stdinOpen | Docker `Config.Tty`, `OpenStdin`; Podman `Terminal`, `Stdin` | Inspect and `plan` compare both. A terminal container's log output is one stream; `dill logs` reads it as such. Dill does not attach to the container |
| shmSize | Docker `HostConfig.ShmSize`; Podman `ShmSize` | Inspect and `plan` compare it when set; unset keeps the engine default (64 MiB) |
| dns, dnsSearch, dnsOptions | Docker `HostConfig.DNS`, `DNSSearch`, `DNSOptions`; Podman `DNSServers`, `DNSSearch`, `DNSOptions`. All rejected with `networkMode = "host"` and `networkOwner` | Inspect and `plan` compare the lists that are set (options as a set). On a Dill network Docker keeps its embedded resolver and uses `dns` as its upstream; Podman's resolver setup differs by version, and custom servers can replace name resolution between services. Disposable and broker profiles reject these fields and the other runtime fields above |
| platform | Docker pulls with the platform and creates with it; Podman pulls with OS, architecture and variant and creates with the same image selection | A local image of another platform does not satisfy `pullPolicy = "missing"`. `plan` compares the image's OS and architecture, and the variant where the engine reports it: Docker does; Podman (4.x and 5.x) does not, so a variant change is detected only through the configuration hash |
| extraHosts | Docker `ExtraHosts` and Podman `HostAdd`, as `host:address` (IPv6 unbracketed); host names are lower-cased | `host-gateway` resolves to the host's gateway address on Docker and to Podman's `host.containers.internal` address, which can be unavailable on host or none networking or when containers.conf sets it to `none`: Podman then fails at container start. Compared in order |
| logging | Docker `LogConfig` with `max-size` in bytes, `max-file` and `compress`; Podman `LogConfiguration` driver and maximum size | Podman has no `local` driver, `maxFile` or `compress`: rejected before mutation. Podman reports the log size rounded, so `plan` compares the rounded value. Only options the service sets are compared |
| tmpfs `size`, `mode`, `noexec`, `nosuid`, `nodev` | Docker uses the mount API, or `HostConfig.Tmpfs` where it cannot express the options (a flag turned off, or mode 0); Podman sets mount options | Docker mounts tmpfs `noexec`, `nosuid` and `nodev` by default, Podman only `nosuid` and `nodev`, so Dill sends every flag explicitly (the schema defaults are all true; an existing Podman tmpfs without the flag is replaced once). Podman tmpfs mounts are absent from its inspected mounts, so `plan` reads them from the host config. Disposable and broker profiles reject all of these fields |
| dependsOn | Dill DAG controls order | Readiness depends on runtime state; no new job or namespace semantics |

`exec`, `top`, and `cp` pin the subprocess to the same endpoint as the SDK.
Docker CLI TLS environment must be consistent with the SDK; Podman CLI must be
installed and able to use the selected URL. Each command inspects the configured
container name, verifies stack/service ownership, and uses the immutable ID;
missing or foreign containers fail without launching the command. Relative
`logs --since` durations are converted to an absolute UTC timestamp before either
API call. `0s` means now and negative durations denote future timestamps;
bare `0` and decimal Unix zero forms mean the Unix epoch. Accepted absolute
inputs use Docker's timestamp parser (including local-time dates interpreted in
the client's timezone), and are converted to UTC for both adapters. Values
outside RFC3339's year range and invalid inputs are rejected before a request.
Status ports are sorted; Podman now uses HTTP 404 rather than error text for
missing-container results. Docker's human status string and Podman's state string
are intentionally not presented as equivalent.

This is a migration change: configurations that relied on Podman silently
ignoring devices, or used unsupported network modes or unpublished ports, now
fail early. Use a verified supported configuration or Docker where appropriate.
A passing capability check is not a host check and does not certify an entire
fixture. CI runs live Docker and Podman integration tests, but full cross-engine
field/no-op/failure conformance remains #18 ([current state](design/conformance-current.md)); no support claim follows from Pkl
evaluation.
