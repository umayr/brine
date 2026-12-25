# Docker and Podman differences

A declared property behaves the same on both engines, is rejected before anything changes, or has a limit listed here. `dill caps --engine docker|podman` prints the adapter limits as JSON (`engine`, `devices`, `unpublishedPorts`, `networkModes` (null: any), `logDrivers`, `logRotation`); it does not contact a host. CI tests Docker and Podman 4.9.

## Rejected

| Request | Refused on |
|---|---|
| Unpublished ports, `networkMode = "bridge"` | Podman |
| `local` log driver, `maxFile`, `compress` | Podman |
| A colon in a device path | Podman |
| Device permissions without both `r` and `w` | rootless Podman, which cannot hold a container to them |
| More than one network on a service | Podman before 5 |
| `macvlan`, `ipvlan` | rootless engines; Podman before 5 |
| `macAddress` | Docker before 25 |

## Rootful and rootless

| Feature | Docker rootful | Podman rootful | Rootless (either) |
|---|---|---|---|
| `privileged`, `pidMode = "host"`, dangerous `capAdd` | with authorization | with authorization | refused |
| Secret files | yes (no userns remap) | yes (no userns remap) | refused |
| `shared`/`slave` bind propagation | yes, on a shared mount | yes | may be refused |
| `ulimits` above the user's hard limit, or -1 | yes | yes | capped to the hard limit (Podman) |

## Changes Podman hides from `plan`

Its API does not report these. A recipe change is still planned (as `configuration`, in JSON `config_hash`); a change made outside Dill is not seen.

| Property | What Podman reports |
|---|---|
| `platform` variant (`arm/v6`, `v7`) | OS and architecture only; `missing` also accepts another variant |
| `logging.maxSize` | rounded to four digits |
| `capDrop` | effective sets only: dropping a non-default capability changes nothing; privileged containers and images labelled `io.containers.capabilities` cannot be compared |
| `sysctls` | nothing |
| `relabel` of a bind mount | nothing |
| `devices`, `gpus` | rootless: nothing; rootful: the device nodes, without permissions |

On Podman 4.x, `podman update` can change resource limits without `inspect` showing it.

## Other differences

- On `macvlan` and `ipvlan`, Docker resolves service names and Podman does not.
- On Podman, a variable that `containers.conf` gives every container is listed as removed when a recipe changes.
- A plan sees a fixed address changed outside Dill on Docker, and on Podman only while the container runs.

- `restart` delay and backoff are the engine's.
- `host-gateway` is the host's gateway on Docker and `host.containers.internal` on Podman, which may be unavailable with host or no networking.
- Custom `dns` on a Dill network: Docker uses it as the upstream of its own resolver; Podman may lose name resolution between services.
- Podman needs a Docker-format image to carry a `HEALTHCHECK`.
- Engine defaults Dill takes from `containers.conf` (capabilities) show as drift if you change them.

## Cancellation

| Command | Deadline | SIGINT or SIGTERM | Left behind |
|---|---|---|---|
| `up` | `--timeout` | handled | exit 1; new containers [stay in place](lifecycle-failures.md#after-a-failed-up) (`--rollback` restores the old ones) |
| `start`, `restart` | `--timeout` (not the stop before a restart) | handled | exit 1; containers stay, and what `restart` had stopped is started again |
| `stop`, `down`, `rm`, `teardown` | none | handled | the container, network, volume or image in turn is finished and the rest stays; exit 1 if there is any; rerunning is safe |
| `recover` | none | handled | every service is seen through |
| `job` | `--timeout` | handled | exit 1; a job that has started [runs on](jobs.md), and its outcome is unknown |
| `exec`, `top`, `cp` | none | passed to the engine CLI; exit 1 | process in the container may keep running; `cp` may be partial |
| `logs` | none | exit 130 | nothing |
| the others | | exit 1 | nothing |

What is being finished gets its stop's grace period and up to two minutes. A second Ctrl-C ends Dill at once: treat what it did as [unknown](lifecycle-failures.md#unknown-outcomes).
