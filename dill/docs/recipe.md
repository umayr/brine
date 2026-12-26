# Recipe reference

A recipe is a Pkl file that amends Dill's schema and sets `config`. Dill reads `compose.pkl` unless `-f` names another file.

```pkl
amends "dill:schema@0.43.0"

config {
  name = "web"
  engine = "docker"
  services {
    ["web"] {
      image = "nginx:alpine"
      ports { new Port { target = 80; published = 8080 } }
    }
  }
}
```

Unknown properties and duplicate keys are errors. A recipe may have `local` values of its own at the top, and Pkl loops and `read("env:NAME")` work. Omitted optional properties leave the engine or image default. Removing a property from a deployed service recreates its container. [`dill.pkl`](../dill.pkl) is the source of this page.

## The version in the first line

`dill:schema@0.43.0` is Dill's schema, and the version of Dill the recipe was **written for**. Dill always reads it with the one schema inside the program; nothing is downloaded or taken from Pkl's cache.

- From **0.33.0** up to the program's own version: read, and a deployed stack stays as it is.
- Newer: refused with "Written for Dill 0.45. This is 0.43: upgrade Dill."
- Older: refused. Change it to the version the message names, then check the plan.

`dill:schema` without a version works too, and means the schema of whichever Dill reads the recipe. Write the version anyway: only then can an older Dill say that the recipe was written for a newer one, instead of naming a field it does not know.

New settings work with an old version, but only in a Dill that has them: raise the version when you use one.

`import "dill:restic@0.43.0" as restic` and `dill:rclone` are the ready-made [backup blocks](../../docs/offsite-backups.md). An import of a short name needs its `as`.

The long address `package://pkg.ushd.ca/dill@0.43.0#/dill.pkl` means exactly the same, and changing one into the other changes nothing in a deployed stack. Only Dill (0.43 or later) and Brine know the short names. For other editors and for `pkl` without Dill, write the long address: that package is published.

## Files that recipes share

Files written for different versions, by short name or long address, work together: all get the same schema. Every version that the recipe or a file it imports names must be one this Dill reads, also in an import that nothing uses.

**Pieces to import**: values, functions and types. Such a file belongs to the recipe that imports it, so it can do without a version.

```pkl
// shared/web.pkl
import "dill:schema" as dill

health: dill.HealthCheck = new {
  test = new dill.ShellTest { script = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
}

function app(image_: String, port: Int): dill.Service = new {
  image = image_
  restart = "unless-stopped"
  healthcheck = health
  ports { new { target = 80; published = port } }
}
```

```pkl
// blog/compose.pkl
amends "dill:schema@0.43.0"
import "../shared/web.pkl"

config {
  name = "blog"
  services { ["web"] = web.app("nginx:alpine", 8080) }
}
```

**A template to amend**: a recipe with parts left to fill in. Its version is that of the recipes that amend it.

```pkl
// shared/site.pkl
amends "dill:schema@0.43.0"

config {
  services {
    ["web"] {
      image = "nginx:alpine"
      restart = "unless-stopped"
      memLimit = 128.mib
    }
  }
}
```

```pkl
// shop/compose.pkl
amends "../shared/site.pkl"

config {
  name = "shop"
  services {
    ["web"] {
      memLimit = 256.mib
      ports { new { target = 80; published = 8081 } }
    }
  }
}
```

In Brine, such files are in the stack's folder or in its [Git repository](../../docs/git.md#files-that-stacks-share).

## What a recipe may reach

Reading a recipe never uses the network. No option turns that on.

| | |
|---|---|
| Files, by `import` and `read` | yes. In Brine only those in the stack's folder |
| `.pkl` files elsewhere in the stack's Git repository, by `import` | yes. In Brine only those [Git tracks](../../docs/git.md#files-that-stacks-share), at the stack's commit |
| Variables, by `read("env:NAME")` | yes. In Brine only the stack's own |
| Dill's schema, and Pkl's own modules (`pkl:math`) | yes, they are inside the program |
| `https:` and `http:` | no |
| Any other package | no, also when Pkl has it in its cache |

What is refused is named with its line. Copy the file into the stack's folder, or into its Git repository, and import it from there.

A `PklProject` beside the recipe may name Dill's schema (`import "@dill/dill.pkl"`). Its other dependencies are refused when the recipe imports them, a folder given by path too (import its files by path instead), and its `allowedModules`, `allowedResources`, `moduleCacheDir`, proxy and external readers have no effect.

## Value formats

| Type | Format |
|---|---|
| Name (stack, service, job, volume, network) | letter or digit, then letters, digits, `_` `.` `-`; up to 255. `containerName` and volume `name` need at least 2 |
| Image | no whitespace |
| User | `name` or `uid`, optionally `:group` |
| Secret name | lowercase letter, then up to 62 of `a-z`, `0-9`, `-` |
| Duration, size | Pkl units: `10.s`, `5.min`, `512.mib` |
| Capability | Linux name without `CAP_`, such as `NET_ADMIN` |

## `config`

| Property | Type | Default | Meaning |
|---|---|---|---|
| `name` | Name | adjective-animal derived from the file path | Stack name. Set it: moving the file changes a derived name. Not `bridge`, `default`, `host` or `none` ([why](networks.md#rules)) |
| `engine` | `"podman"`, `"docker"` | [the one that answers](commands.md#which-engine-dill-talks-to) | Write it where both run |
| `services` | Mapping of `Service` | required | |
| `volumes` | Mapping of `Volume` | empty | Every mounted named volume must be declared |
| `networks` | Listing of `Network` | empty | |
| `secrets` | Listing of `SecretRequirement` (`name`) | empty | See [secrets](secrets.md) |
| `jobs` | Mapping of `Job` | empty | See [jobs](jobs.md) |

## Service

### Process

Argument lists (`entrypoint`, `command`, a health check's `argv`, a snapshot's
`save`, `restore` and `remove`) are written `List("a", "b")` or `{ "a"; "b" }`.

| Property | Type | Default | Meaning |
|---|---|---|---|
| `image` | Image | required | |
| `containerName` | Name | `<stack>_<service>` | Must be unique |
| `pullPolicy` | `"always"`, `"missing"`, `"never"` | `"missing"` | `always` pulls, then recreates only if the image ID changed |
| `platform` | `linux/amd64`, `arm64`, `arm/v7`, `arm/v6`, `386`, `ppc64le`, `s390x`, `riscv64` | engine | Written as `"linux/arm64"` |
| `entrypoint` | non-empty List | image | Replaces the entrypoint; also drops the image command unless `command` is set |
| `command` | non-empty List | image | Arguments |
| `workingDir` | absolute path | image | |
| `user` | User | image | |
| `groupAdd` | distinct Listing of ID or group name | none | Supplementary groups |
| `environment` | Mapping | none | Keys are non-empty, without `=` |
| `labels` | Mapping | none | `dill.` keys are reserved |
| `init` | Boolean | engine | Run an init process |
| `tty`, `stdinOpen` | Boolean | off | |
| `stopSignal` | `SIG…` name | image, else SIGTERM | |
| `stopGracePeriod` | whole seconds | engine (10 s) | Time before the kill |
| `logging` | `JsonFileLogging`, `LocalLogging`, `JournaldLogging`, `NoLogging` | engine | |

`JsonFileLogging` and `LocalLogging` take `maxSize` (size), `maxFile` (1 to 1000) and `compress`; the last two need `maxSize`.

### Lifecycle

| Property | Type | Default | Meaning |
|---|---|---|---|
| `restart` | `"no"`, `"always"`, `"on-failure"`, `"unless-stopped"` | `"no"` | |
| `restartRetries` | Int ≥ 0 | no limit | Only with `on-failure`; 0 is no limit. Delay and backoff are the engine's |
| `dependsOn` | Listing of `Dependency`, one per service | none | |
| `healthcheck` | `HealthCheck` | image | |
| `hooks` | `LifecycleHooks` | none | Run [jobs](jobs.md) |
| `snapshot` | `ContainerSnapshot` | none | [Save data before an update](data.md#snapshots) |

`Dependency`:

| Property | Default | Meaning |
|---|---|---|
| `service` | required | Service name |
| `condition` | `"ready"` | `ready`: healthy if a health check is declared, else running. `started`: running. `healthy`: passes the declared check or the image's `HEALTHCHECK`. `completed`: exits 0 (needs `restart = "no"`) |
| `required` | `true` | `false`: ignore a service missing from the recipe; a failed condition releases the consumer and `up` reports partial failure |
| `onReplace` | `"none"` | `"restart"` or `"recreate"` this service when `up` replaces the dependency |

After a reboot the engine starts containers by their `restart`:

| `restart` | Docker | Podman |
|---|---|---|
| `"no"` | stays down | stays down |
| `"on-failure"` | starts if it ended with an error | stays down |
| `"unless-stopped"` | starts, unless you stopped it | the same on a new Podman; **an older one, such as 5.4, leaves it down** |
| `"always"` | starts, even if you stopped it | the same |

Podman needs its `podman-restart` service enabled, and rootless Podman lingering too (`loginctl enable-linger`). Brine's Plan warns when the Podman leaves `"unless-stopped"` down; use `"always"` there. See also [storage that is late](data.md#storage-markers).

A declared check wins over the image's, and `NoTest` never counts as healthy. Dill checks an image-only `HEALTHCHECK` before it changes containers, not in `plan` or `validate`. On Podman only Docker-format images can carry one. A finished `completed` dependency is not rerun unless it failed or changed. Cycles are errors.

Services with no dependency between them start in parallel, at most 4 at a time, and each Dill process pulls at most 2 images at once. Stops and removals run one at a time, dependents first.

`HealthCheck`: `test` is `ExecTest { argv }`, `ShellTest { script }` or `NoTest {}` (disables the image's). `interval`, `timeout`, `startPeriod` are at least 1 ms; `retries` at least 1.

`LifecycleHooks`: `beforeUp` and `afterUp` list `UpHook { job; onChange }` where `onChange` is `"create"`, `"replace"` or `"createOrReplace"` (default). `beforeDown` and `afterDown` list `DownHook { job }`.

### Mounts, ports, networking

| Property | Type | Default | Meaning |
|---|---|---|---|
| `mounts` | Listing of mounts, distinct targets | none | See below |
| `shmSize` | size ≥ 1 byte | engine (64 MiB) | `/dev/shm` |
| `readOnlyRootFilesystem` | Boolean | `false` | |
| `ports` | Listing of `Port` | none | |
| `networks` | Listing of `NetworkAttachment` | the stack network | [Networks](networks.md) |
| `networkMode` | `"bridge"`, `"host"`, `"none"` | unset | `host` and `none` exclude `ports`, `networks`, `networkOwner` |
| `networkOwner` | service name | none | [Share its network namespace](networks.md#share-another-services-network) |
| `hostname` | DNS name, ≤ 64 | engine | Not with host mode or `networkOwner` |
| `extraHosts` | Listing of `ExtraHost { hostname; address }` | none | `address` is an IP or `"host-gateway"` |
| `dns` | distinct IPs | engine | |
| `dnsSearch`, `dnsOptions` | distinct strings | engine | The three DNS properties exclude host mode and `networkOwner` |

Mounts (every `target` is an absolute container path other than `/`):

| Mount | Properties |
|---|---|
| `VolumeMount` | `volume` (declared name), `target`, `readOnly` (false) |
| `BindMount` | `source` (absolute, or `./` and `../` relative to the recipe), `target`, `readOnly` (false), `propagation`, `relabel`, `expect`, `owner` |
| `TmpfsMount` | `target`, `size`, `mode` (0 to `0o7777`), `noexec`, `nosuid`, `nodev` (all true) |

- A bind never creates a missing host path; `up` fails. The exception is a paired host, or Brine, shipping the project: it makes the missing folder of a relative `source`, owned by root.
- `owner { uid = 999; gid = 999 }` gives such a new folder to that user, for an image that does not run as root. Only for a relative `source`; a folder that is already there is never changed. The plan warns when a container's user is known not to be able to write the folder.
- `propagation` is `private`, `rprivate` (default), `shared`, `rshared`, `slave` or `rslave`. The `shared` and `slave` modes need a shared host mount; rootless Podman may refuse them.
- `relabel = "shared"` or `"private"` gives the source, and all in it, the SELinux label containers may use, as `:z` and `:Z` do in Compose; a private one is for this container alone. Without SELinux it changes nothing. It is refused for folders of the system, such as `/etc`, `/usr`, `/home/NAME` and `/var/lib`, where a new label can stop the host from working. On Docker, a source that is missing when the engine starts the container again by itself is made empty.
- `expect = new StorageMarker { id = "…"; file = ".dill-storage" }` refuses to use the wrong storage. Needs an absolute `source`. See [storage markers](data.md#storage-markers).

`Port`: `target` (1 to 65535), `published` (0 to 65535; 0 picks a free port; omitted publishes nothing), `protocol` (`tcp` default, `udp`, `sctp`), `hostIp` (needs `published`). Two services cannot publish the same port and protocol on overlapping addresses; an unset, `0.0.0.0` or `::` address overlaps everything. Nor can one service, except on `0.0.0.0` and `::` together.

`NetworkAttachment`: `network` (a declared name or `"default"`), `aliases` (distinct), and fixed `ipv4Address`, `ipv6Address`, `macAddress`. An IP address needs a network with a subnet holding it: a managed one that declares it, or an external one.

### Limits and privileges

| Property | Type | Meaning |
|---|---|---|
| `memLimit` | size ≥ 6 MiB | |
| `memReservation` | size > 0, ≤ `memLimit` | |
| `cpus` | number ≥ 0.01 | Cores, rounded down to 0.00001 |
| `cpuShares` | 2 to 262144 | |
| `cpuset` | Listing of CPU numbers and `CpuRange { first; last }` | |
| `pidsLimit` | positive, or -1 (unlimited) | |
| `ulimits` | Mapping: name to number or `Ulimit { soft; hard }` | -1 is unlimited. Names: `core cpu data fsize locks memlock msgqueue nice nofile nproc rss rtprio rttime sigpending stack` |
| `sysctls` | Mapping | Only `net.*`, `kernel.shm*`, `kernel.msg*`, `kernel.sem`, `fs.mqueue.*`; no `net.*` with host mode or `networkOwner` |
| `devices` | Listing of `Device { hostPath; containerPath; permissions }` | `hostPath` under `/dev/`; permissions from `r w m`, default `rwm`. A folder such as `/dev/dri` gives all in it |
| `gpus` | `"all"`, a number from 1 to 128, or Listing of names | NVIDIA only; see [GPUs](#gpus) |
| `capAdd` | distinct capabilities | |
| `capDrop` | distinct capabilities or `"ALL"` | A named capability cannot be in both lists |
| `noNewPrivileges` | Boolean (false) | |
| `privileged` | Boolean (false) | Needs authorization |
| `pidMode` | `"host"` | Shares the host's processes; needs authorization |
| `secrets` | Listing of `SecretGrant` | One per secret; see [secrets](secrets.md) |

`SecretGrant`: `name`, `target` (under `/run/secrets/`), `uid` and `gid` (0), `mode` (`0o400` default, or `0o440`).

**Privileged services.** `privileged`, `pidMode = "host"` and a `capAdd` of `SYS_ADMIN`, `SYS_MODULE`, `SYS_RAWIO`, `SYS_PTRACE`, `BPF`, `PERFMON`, `MAC_ADMIN` or `DAC_READ_SEARCH` can take over the host. `dill up` refuses them unless you pass both `--allow-privileged` and `--engine-socket`, and the engine is local and rootful:

```sh
dill up --allow-privileged --engine-socket /run/podman/podman.sock
```

Do not use the flag in unattended deploys. Rootless Podman cannot run these services. Brine deploys never get this authority.

## GPUs

`gpus` gives a service NVIDIA GPUs: `"all"`, the first few by number, or some by index or UUID as `nvidia-smi -L` lists them (`gpus { "0" }`). The host needs the driver and the [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html), set up for the engine: for Docker its runtime, for Podman a CDI file. `up` finds out before it stops anything, and refuses with the engine's reason.

```pkl
["ollama"] {
  image = "docker.io/ollama/ollama:latest"
  gpus = "all"
  ports { new Port { target = 11434; published = 11434; hostIp = "127.0.0.1" } }
  mounts { new VolumeMount { volume = "ollama"; target = "/root/.ollama" } }
}
```

On Docker an image gets compute and `nvidia-smi` unless it asks for more. For video encoding, as in Jellyfin or Immich, set `environment { ["NVIDIA_DRIVER_CAPABILITIES"] = "compute,video,utility" }`. Podman gives everything.

AMD and Intel GPUs are `devices`. The user in the container must be allowed to open them: `groupAdd` takes the number of the host's group, from `stat -c %g /dev/dri/renderD128`.

```pkl
["jellyfin"] {
  image = "docker.io/jellyfin/jellyfin:latest"
  user = "1000:1000"
  devices { new { hostPath = "/dev/dri" } }
  groupAdd { 992 }
  ports { new Port { target = 8096; published = 8096 } }
  mounts {
    new VolumeMount { volume = "jellyfin-config"; target = "/config" }
    new VolumeMount { volume = "jellyfin-cache"; target = "/cache" }
    new BindMount { source = "/srv/media"; target = "/media"; readOnly = true }
  }
}
```

Compute on AMD (ROCm) needs `/dev/kfd` as well. With rootless Podman `groupAdd` does not help: the user that runs Podman must be able to open the device itself.

## Volume

| Property | Default | Meaning |
|---|---|---|
| `ownership` | `"managed"` | `managed`: Dill creates it. `external`: must exist, never created, labelled or removed |
| `name` | `<stack>_<key>` | Engine name; required for external |
| `driver`, `driverOptions`, `labels` | none | Managed only. Do not put credentials in options |
| `expect` | none | [Storage marker](data.md#storage-markers) |

See [data](data.md).

## Network

| Property | Default | Meaning |
|---|---|---|
| `name` | required | Not `default` |
| `ownership` | `"managed"` | `external` must already exist |
| `engineName` | `name` (external), `<stack>_<name>` (managed) | Must be unique. Not `bridge`, `host`, `none`, `default` |
| `driver` | bridge | `"bridge"`, `"macvlan"` or `"ipvlan"`, managed only |
| `parent` | none | Host interface; required by `macvlan` and `ipvlan` |
| `mode` | `bridge` (macvlan), `l2` (ipvlan) | macvlan: `bridge`, `private`, `vepa`, `passthru`; ipvlan: `l2`, `l3`, `l3s` |
| `ipv4`, `ipv6` | engine picks | `Subnet { subnet; gateway; ipRange }`, `ipRange` optional; `macvlan` and `ipvlan` need `ipv4`; [own addresses](networks.md#give-a-container-its-own-address-at-home) |
| `internal` | `false` | No outside connectivity; managed only |

## Job

| Property | Default | Meaning |
|---|---|---|
| `image`, `command` | required | `command` is appended to the image's entrypoint; on an image with none its first item is the executable |
| `entrypoint` | image | Non-empty List that replaces the image entrypoint; `command` is then its arguments |
| `user`, `environment`, `capDrop`, `noNewPrivileges`, `pullPolicy`, `secrets`, `mounts` | as a service | |
| `dependsOn` | none | Services that must run first |
| `afterJobs` | none | Jobs that must finish first |
| `trigger` | `"eachDeployment"` | or `"manual"` |
| `timeout` | none | Per attempt, whole seconds |
| `successExitCodes` | `0` | `= new Listing { 2 }` replaces; `{ 2 }` adds |
| `attempts` | 1 | 1 to 5; only failures are retried |

## ContainerSnapshot

| Property | Default | Meaning |
|---|---|---|
| `image`, `save` | required | Image, and the command that saves, appended to its entrypoint |
| `restore` | none | Command that puts a snapshot back |
| `remove` | none | Command that deletes a stored copy |
| `keep` | required | `count` (≥ 1), `age` (whole seconds) or both |
| `saveWhile` | `"stopped"` | or `"running"` |
| `timeout` | none | Per command. A restore and its safety save default to 6 h |
| `user`, `environment`, `secrets`, `mounts`, `pullPolicy` | as a service | |

Ready-made blocks that save with restic or rclone: [off-machine backups](../../docs/offsite-backups.md).
