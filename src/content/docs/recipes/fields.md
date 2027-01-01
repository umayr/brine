---
title: All recipe fields
description: Every field of a recipe with its type, default and meaning.
---

Look up any field of a recipe.

- Leave out a field with no default, and the image or engine decides.
- An unknown field is an error.
- A change to a service replaces its container. `hooks`, `snapshot` and `pullPolicy` do not.
- Removing a setting that was not the default replaces it too.

## Value formats

| Type | How to write it |
|---|---|
| Name | A letter or digit, then letters, digits, `_` `.` `-`. Up to 255. `containerName` and `engineName` of a volume need at least 2 |
| Port name | Lowercase letters, digits, `-`, up to 63 |
| Secret name | A lowercase letter, then up to 62 of `a-z`, `0-9`, `-` |
| Image | No spaces |
| User | `name` or `uid`, optionally `:group` |
| Path | Absolute, without `..`, `.`, `//` or a slash at the end |
| Duration, size | `10.s`, `5.min`, `512.mib`, `1.5.gib` |
| List | `{ "a"; "b" }` |

## Stack

| Field | Type | Default | Meaning |
|---|---|---|---|
| `name` | name | two words from the file's path | The stack. Set it, so that moving the file changes nothing. Not `bridge`, `default`, `host`, `none` |
| `engine` | `"docker"`, `"podman"` | the one on the host | Which engine |
| `services` | entries of [service](#service) | required | Containers that keep running |
| `jobs` | entries of [job](#job) | none | Commands that run and end |
| `volumes` | entries of [volume](#volume) | none | Every named volume that is mounted |
| `networks` | entries of [network](#network) | none | Networks besides the stack's own, `default` |
| `secrets` | list of secret names | none | The names the stack needs, never values |

## Service

| Field | Type | Default | Meaning |
|---|---|---|---|
| `image` | image | required | What to run |
| `containerName` | name | `<stack>_<service>` | Fixed container name, unique on the host |
| `pullPolicy` | `"always"`, `"missing"`, `"never"` | `"missing"` | When to pull. `always` replaces the container only if the image changed |
| `platform` | `linux/amd64`, `arm64`, `arm/v7`, `arm/v6`, `386`, `ppc64le`, `s390x`, `riscv64`, each as `"linux/…"` | engine | Platform of the image |
| `entrypoint` | list | image | Replaces the image's program, and drops its arguments |
| `command` | list | image | Arguments for the program |
| `workingDir` | path | image | Working folder |
| `user` | user | image | Who the process runs as |
| `groupAdd` | list of group numbers or names | none | Extra groups |
| `environment` | entries of text | none | Variables; a name has no `=` |
| `secrets` | entries of [secret grant](#secret-grant) | none | Secret files to mount |
| `labels` | entries of text | none | Container labels. `dill.` is reserved |
| `init` | true/false | engine | Run a small init process |
| `tty`, `stdinOpen` | true/false | off | Terminal and open input |
| `stopSignal` | `"SIGINT"`, `"SIGHUP"` and other signal names | image, else `SIGTERM` | What asks it to stop |
| `stopGracePeriod` | whole seconds | engine, 10 s | Wait before it is killed |
| `logging` | [logging](#logging) | engine | Where output goes |
| `restart` | `"no"`, `"always"`, `"on-failure"`, `"unless-stopped"` | `"unless-stopped"` | When the engine restarts it |
| `restartRetries` | number, 0 or more | no limit | Only with `on-failure`; 0 is no limit |
| `dependsOn` | entries of [dependency](#dependency) | none | What it waits for |
| `healthcheck` | [health check](#health-check) or `false` | image | Whether it works |
| `hooks` | [hooks](#hooks) | none | Jobs around start and stop |
| `snapshot` | [snapshot](#snapshot) | none | Save data before updates and on a schedule |
| `mounts` | entries of [mount](#mount) by path in the container | none | Volumes, folders, memory |
| `shmSize` | size, 1 byte or more | engine, 64 MiB | Size of `/dev/shm` |
| `readOnlyRootFilesystem` | true/false | `false` | No writing outside mounts |
| `ports` | entries of [port](#port) | none | Ports, each under a word such as `web` |
| `networks` | entries of [attachment](#network-attachment) | the stack network | Which networks |
| `network` | `"bridge"`, `"host"`, `"none"`, or `{ service = "vpn" }` | unset | In place of `networks`. Only `"bridge"` goes with `ports` |
| `hostname` | host name, up to 64 | engine | Not with `host` or a shared network |
| `extraHosts` | list of `new { hostname = "…"; address = "…" }` | none | Lines of `/etc/hosts`. `"host-gateway"` is the host |
| `dns` | list of IP addresses | engine | DNS servers |
| `dnsSearch`, `dnsOptions` | list of text | engine | Search domains and resolver options. The three DNS fields do not go with `host` or a shared network |
| `memLimit` | size, 6 MiB or more | none | Hard memory limit |
| `memReservation` | size up to `memLimit` | none | Soft memory reservation |
| `cpus` | number, 0.01 or more | none | CPU cores |
| `cpuShares` | 2 to 262144 | engine | CPU weight |
| `cpuset` | text, such as `"0,2,4-7"` | all | CPUs it may use |
| `pidsLimit` | positive, or -1 | engine | Most processes; -1 is no limit |
| `ulimits` | entries: a number or `{ soft = …; hard = … }` | engine | -1 is no limit. `core cpu data fsize locks memlock msgqueue nice nofile nproc rss rtprio rttime sigpending stack` |
| `sysctls` | entries of text | none | `net.*`, `kernel.shm*`, `kernel.msg*`, `kernel.sem`, `fs.mqueue.*`. No `net.*` with `host` or a shared network |
| `devices` | list of [device](#device) | none | Host devices |
| `gpus` | `"all"`, 1 to 128, or list of names | none | NVIDIA GPUs |
| `capAdd` | list of capability names without `CAP_` | none | Add, such as `"NET_ADMIN"` |
| `capDrop` | list of capability names, or `"ALL"` | none | Drop. A name cannot be in both lists |
| `noNewPrivileges` | true/false | `false` | No gaining rights through setuid files |
| `privileged` | true/false | `false` | Full host rights. [Only with `dill`](/dill/commands/#privileged-services) |
| `pidMode` | `"host"` | own | See the host's processes. Same rule |

### Dependency

| Field | Default | Meaning |
|---|---|---|
| `condition` | `"ready"` | `"ready"`, `"started"`, `"healthy"` or `"completed"` |
| `required` | `true` | `false` ignores a service that is not in the recipe. If the wait fails, the deploy goes on and reports it |
| `onReplace` | `"none"` | `"restart"` or `"recreate"` this service when the other is replaced |

Services must not wait for each other in a circle.

### Health check

| Field | Default | Meaning |
|---|---|---|
| `test` | required | A list runs a program; text runs in the shell |
| `interval` | 15 s | Time between checks, at least 1 ms |
| `timeout` | 10 s | Longest one check, at least 1 ms |
| `retries` | 5 | Failures in a row, at least 1 |
| `startPeriod` | 60 s | Failures do not count at first |

`= null` in place of a default leaves it to the engine. On Podman, only Docker-format
images can carry their own check.

### Hooks

| Field | Meaning |
|---|---|
| `canStop` | List of job names asked whether the running container may be stopped before anything stops, replaces, restarts or removes it. Exit 0 is yes; any other is not now. 30 s without a `timeout` |
| `beforeStop` | List of job names run once every `canStop` job said yes, before anything is stopped, saved or replaced. One that fails ends the request with nothing stopped. Not on going back after a failed update |
| `beforeUp`, `afterUp` | Entries by job name, such as `["migrate"] {}`. `onChange` is `"create"`, `"replace"` or `"createOrReplace"` (default) |
| `check` | List of job names that [check the app](/stacks/jobs/#check-an-update), such as `{ "works" }` |
| `afterStart` | List of job names run after every start of the container, once it is ready and after `afterUp`. One that fails leaves the change applied |
| `beforeDown`, `afterDown` | List of job names, such as `{ "drain" }` |

Jobs of one list run in the order written. A job with `runIn` can be in `canStop`, `beforeStop` and `afterStart` only. A `canStop` job with an `image` must change nothing, as a `check` does.

### Port

| Field | Default | Meaning |
|---|---|---|
| `target` | required | Container port, 1 to 65535 |
| `published` | not opened | Host port, 0 to 65535. 0 picks a free one |
| `protocol` | `"tcp"` | `"tcp"`, `"udp"` or `"sctp"` |
| `hostIp` | all addresses | Host address. Needs `published` |

Two ports with the same number and protocol cannot overlap on an address.

### Mount

A mount takes exactly one of `volume`, `bind` and `tmpfs = true`.

| Field | For | Default | Meaning |
|---|---|---|---|
| `volume` | | | A name in `volumes` |
| `bind` | | | A host path, absolute or starting `./` or `../` |
| `tmpfs` | | | `true` keeps it in memory |
| `readOnly` | volume, bind | `false` | No writing |
| `propagation` | bind | `"rprivate"` | `private`, `rprivate`, `shared`, `rshared`, `slave`, `rslave`. Shared and slave need a shared host mount |
| `relabel` | bind | none | SELinux label: `"shared"` or `"private"`. Refused for system folders such as `/etc` |
| `expect` | bind | none | `{ id = "…"; file = ".dill-storage" }`, a [storage marker](/recipes/data/#require-a-storage-marker). Needs an absolute path |
| `owner` | bind with `./` | root | `{ uid = …; gid = … }` for a folder Brine creates |
| `size` | tmpfs | engine | Size limit |
| `mode` | tmpfs | engine | Permission bits, 0 to `0o7777` |
| `noexec`, `nosuid`, `nodev` | tmpfs | `true` | Set `false` to allow |

### Logging

| Field | Default | Meaning |
|---|---|---|
| `driver` | required | `"json-file"`, `"local"`, `"journald"` or `"none"` |
| `maxSize` | none | Rotate at this size. `json-file` and `local` |
| `maxFile` | engine | Files kept, 1 to 1000. Needs `maxSize` |
| `compress` | engine | Needs `maxSize` |

### Device

| Field | Default | Meaning |
|---|---|---|
| `hostPath` | required | Under `/dev/` |
| `containerPath` | `hostPath` | Path in the container |
| `permissions` | `"rwm"` | Of `r`, `w`, `m` |

### Secret grant

| Field | Default | Meaning |
|---|---|---|
| `target` | `/run/secrets/<name>` | Under `/run/secrets/` |
| `uid`, `gid` | 0 | Owner of the file |
| `mode` | `0o400` | `0o400` or `0o440` |
| `variable` | none | Also set this [variable](/stacks/secrets/) to the file's content. Two grants, or `environment`, cannot set the same one |

### Network attachment

| Field | Meaning |
|---|---|
| `aliases` | Extra names on this network |
| `ipv4Address`, `ipv6Address` | Fixed address. The network needs a subnet that holds it, not the gateway |
| `macAddress` | Fixed MAC address; not on `ipvlan` |

## Volume

| Field | Default | Meaning |
|---|---|---|
| `ownership` | `"managed"` | `"external"` must exist and is never changed |
| `engineName` | `<stack>_<name>` | Name in the engine. Required if external |
| `driver`, `driverOptions`, `labels` | none | Managed only. No passwords in options |
| `expect` | none | [Storage marker](/recipes/data/#require-a-storage-marker) |

## Network

| Field | Default | Meaning |
|---|---|---|
| `ownership` | `"managed"` | `"external"` must exist |
| `engineName` | `<stack>_<name>`; if external, the name | Not `bridge`, `host`, `none`, `default` |
| `driver` | bridge | `"bridge"`, `"macvlan"`, `"ipvlan"`. Managed only |
| `parent` | none | Host interface; required for the last two |
| `mode` | `bridge` or `l2` | macvlan: `bridge`, `private`, `vepa`, `passthru`. ipvlan: `l2`, `l3`, `l3s` |
| `ipv4`, `ipv6` | engine picks | `{ subnet = "…"; gateway = "…"; ipRange = "…" }`; `ipRange` optional. `macvlan` and `ipvlan` need `ipv4` |
| `internal` | `false` | No outside access. Not for `macvlan`, `ipvlan` or external |

## Job

| Field | Default | Meaning |
|---|---|---|
| `image`, `command` | required | `image` is not with `runIn`. The command goes to the image's entrypoint. Without one, its first item is the program |
| `runIn` | none | Run `command` in this running service by exec. Sets only `command`, `user` and `timeout`, and only `canStop`, `beforeStop` and `afterStart` may name it |
| `entrypoint` | image | Replaces the entrypoint |
| `user`, `environment`, `secrets`, `mounts`, `pullPolicy`, `capDrop`, `noNewPrivileges`, `extraHosts`, `memLimit`, `cpus`, `pidsLimit`, `init`, `logging` | as a service | |
| `networks` | the stack network | As a service. Others reach the job only by its `aliases` |
| `devices` | none | As a service. A [check](/stacks/jobs/#check-an-update) needs `permissions = "r"` |
| `dependsOn` | none | List of services that must run first |
| `afterJobs` | none | List of jobs that must finish first |
| `trigger` | `"eachDeployment"` | Or `"manual"` |
| `schedule` | none | When Brine [starts a manual job](/stacks/scheduled-jobs/): `every`, `at`, `day`, `zone` |
| `onDeploy` | `"ask"` | What a [deploy that meets a running job](/stacks/running-jobs/) does: also `"restart"` or `"wait"` |
| `timeout` | none | Longest one attempt, whole seconds. 30 s in a `canStop` job, and 5 min in another with `runIn`, unless set |
| `successExitCodes` | `{ 0 }` | `= new Listing { 2 }` replaces, `{ 2 }` adds |
| `attempts` | 1 | 1 to 5. Only failures are tried again |

## Snapshot

| Field | Default | Meaning |
|---|---|---|
| `image`, `save` | required | Image and command that saves |
| `restore` | none | Command that puts a copy back |
| `remove` | none | Command that deletes a stored copy |
| `keep` | required | `{ count = 5 }`, `{ age = 30.d }` or both |
| `saveWhile` | `"stopped"` | Or `"running"` |
| `schedule` | none | When Brine [saves by itself](/backups/data/#save-every-night): `every`, `at`, `day`, `zone` |
| `timeout` | none | Per command. A restore and its safety copy default to 6 hours |
| `user`, `environment`, `secrets`, `mounts`, `pullPolicy` | as a service | |

The commands get `DILL_SNAPSHOT_ID`, `DILL_SNAPSHOT_OPERATION`, `DILL_SNAPSHOT_STACK`
and `DILL_SNAPSHOT_SERVICE`. Exit 0 means done.
