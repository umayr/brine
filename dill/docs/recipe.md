# Recipe reference

A recipe is a Pkl file that amends Dill's schema and says what runs: `name`, `services` and the rest, at the top. Dill reads `compose.pkl` unless `-f` names another file.

```pkl
amends "dill:schema@0.45.0"

name = "web"
engine = "docker"
services {
  ["web"] {
    image = "nginx:alpine"
    ports { ["web"] { target = 80; published = 8080 } }
  }
}
```

What has a name is an entry under it: services, jobs, volumes, networks, secrets, ports, mounts and dependencies. A file that amends another changes one entry by its name, and leaves the rest as it was:

```pkl
services { ["web"] { ports { ["web"] { published = 9090 } } } }
```

Unknown properties and duplicate keys are errors. A recipe may have `local` values of its own at the top, and Pkl loops work. Omitted properties without a default here leave the engine or image default. Removing a property from a deployed service recreates its container. [`dill.pkl`](../dill.pkl) is the source of this page.

## Variables

`dill:helpers` reads the variables of a stack, which are not part of the recipe:

```pkl
amends "dill:schema@0.45.0"
import "dill:helpers" as dill

services {
  ["web"] {
    image = "nginx:\(dill.variable("TAG", "alpine"))"
    ports { ["web"] { target = 80; published = dill.variable("PORT", 8080) } }
    environment {
      ["DOMAIN"] = dill.required("DOMAIN")
      when (dill.optional("TZ") != null) { ["TZ"] = dill.required("TZ") }
    }
  }
}
```

| Function | Result |
|---|---|
| `variable(name, otherwise)` | The variable, or `otherwise` when it is not set. It has the type of `otherwise`: text, a whole number or true/false |
| `required(name)` | The variable; the recipe is refused without it |
| `optional(name)` | The variable, or `null` |

Names are capital letters, digits and `_`. In Brine they are the stack's Variables. With `dill`, the variable `PORT` is `DILL_VAR_PORT` in the environment: `DILL_VAR_PORT=9000 dill up`. Passwords belong in [secret files](secrets.md).

## The version in the first line

`dill:schema@0.45.0` is Dill's schema, and the version of Dill the recipe was **written for**. Dill always reads it with the one schema inside the program; nothing is downloaded or taken from Pkl's cache.

- From **0.45.0** up to the program's own version: read, and a deployed stack stays as it is.
- Newer: refused with "Written for Dill 0.46. This is 0.45: upgrade Dill."
- Older: refused. The recipe is written another way since that version: change the
  first line to the version the message names, rewrite the rest as this page
  shows, then check the plan. It should change nothing.

`dill:schema` without a version works too, and means the schema of whichever Dill reads the recipe. Write the version anyway: only then can an older Dill say that the recipe was written for a newer one, instead of naming a field it does not know.

New settings work with an old version, but only in a Dill that has them: raise the version when you use one.

There are two short names, `dill:schema` and `dill:helpers`, and either may leave the version out. `dill:helpers` has the [variables](#variables) and, as `dill.restic` and `dill.rclone`, the ready-made [backup blocks](../../docs/offsite-backups.md).

The long address `package://pkg.ushd.ca/dill@0.45.0#/dill.pkl` means exactly the same, and changing one into the other changes nothing in a deployed stack. Only Dill (0.45 or later) and Brine know the short names. For other editors and for `pkl` without Dill, write the long address: that package is published.

## Files that recipes share

Files written for different versions, by short name or long address, work together: all get the same schema. Every version that the recipe or a file it imports names must be one this Dill reads, also in an import that nothing uses.

**Pieces to import**: values, functions and types. Such a file belongs to the recipe that imports it, so it can do without a version.

```pkl
// shared/web.pkl
import "dill:schema"

health: schema.HealthCheck = new {
  test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1"
}

function app(image_: String, published_: Int): schema.Service = new {
  image = image_
  healthcheck = health
  ports { ["web"] { target = 80; published = published_ } }
}
```

```pkl
// blog/compose.pkl
amends "dill:schema@0.45.0"
import "../shared/web.pkl"

name = "blog"
services { ["web"] = web.app("nginx:alpine", 8080) }
```

**A template to amend**: a recipe with parts left to fill in. Its version is that of the recipes that amend it.

```pkl
// shared/site.pkl
amends "dill:schema@0.45.0"

services {
  ["web"] {
    image = "nginx:alpine"
    memLimit = 128.mib
  }
}
```

```pkl
// shop/compose.pkl
amends "../shared/site.pkl"

name = "shop"
services {
  ["web"] {
    memLimit = 256.mib
    ports { ["web"] { target = 80; published = 8081 } }
  }
}
```

**A template with settings of its own** `extends` the schema instead, and declares each setting `hidden`, so that it is not part of the recipe. A recipe amends the template and sets them like any property:

```pkl
// shared/site.pkl
open module site

extends "dill:schema@0.45.0"

hidden published: Int = 8080
hidden memory: DataSize = 128.mib

services {
  default {
    restart = "always"
  }
  ["web"] {
    image = "nginx:alpine"
    memLimit = memory
    ports { ["web"] { target = 80; published = module.published } }
    dns { "192.0.2.1" }
  }
  ["cache"] { image = "redis:alpine" }
}
```

```pkl
// shop/compose.pkl
amends "../shared/site.pkl"

name = "shop"
published = 8081
memory = 256.mib
services {
  ["web"] {
    dns = new Listing { "192.0.2.2" }
  }
}
```

`services { default { … } }` sets what every service has, here and in the recipes that amend the file; a service that sets the property itself keeps its own.

In a list that a file inherits, `{ … }` adds: `dns { "192.0.2.2" }` would give both servers. `= new Listing { … }` replaces the list, as above. The same holds for `command`, `capAdd`, `successExitCodes` and every other list.

In Brine, such files are in the stack's folder or in its [Git repository](../../docs/git.md#files-that-stacks-share).

## What a recipe may reach

Reading a recipe never uses the network. No option turns that on.

| | |
|---|---|
| Files, by `import` and `read` | yes. In Brine only those in the stack's folder |
| `.pkl` files elsewhere in the stack's Git repository, by `import` | yes. In Brine only those [Git tracks](../../docs/git.md#files-that-stacks-share), at the stack's commit |
| Variables, by `dill:helpers`, or `read("env:NAME")` | yes. In Brine only the stack's own |
| Dill's schema, and Pkl's own modules (`pkl:math`) | yes, they are inside the program |
| `https:` and `http:` | no |
| Any other package | no, also when Pkl has it in its cache |

What is refused is named with its line. Copy the file into the stack's folder, or into its Git repository, and import it from there.

A `PklProject` beside the recipe may name Dill's schema (`import "@dill/dill.pkl"`). Its other dependencies are refused when the recipe imports them, a folder given by path too (import its files by path instead), and its `allowedModules`, `allowedResources`, `moduleCacheDir`, proxy and external readers have no effect.

## Value formats

| Type | Format |
|---|---|
| Name (stack, service, job, volume, network) | letter or digit, then letters, digits, `_` `.` `-`; up to 255. `containerName` and a volume's `engineName` need at least 2 |
| Port name | lowercase letters, digits and `-`, up to 63. It is only a word to change the port by |
| Image | no whitespace |
| User | `name` or `uid`, optionally `:group` |
| Secret name | lowercase letter, then up to 62 of `a-z`, `0-9`, `-` |
| Duration, size | Pkl units: `10.s`, `5.min`, `512.mib` |
| Capability | Linux name without `CAP_`, such as `NET_ADMIN` |

## Stack

| Property | Type | Default | Meaning |
|---|---|---|---|
| `name` | Name | adjective-animal derived from the file path | Stack name. Set it: moving the file changes a derived name. Not `bridge`, `default`, `host` or `none` ([why](networks.md#rules)) |
| `engine` | `"podman"`, `"docker"` | [the one that answers](commands.md#which-engine-dill-talks-to) | Write it where both run |
| `services` | Mapping of `Service`, by name | required | |
| `volumes` | Mapping of `Volume`, by name | empty | Every mounted named volume must be declared |
| `networks` | Mapping of `Network`, by name | empty | |
| `secrets` | Listing of secret names | empty | `secrets { "db-password" }`. See [secrets](secrets.md) |
| `jobs` | Mapping of `Job`, by name | empty | See [jobs](jobs.md) |

## Service

### Process

Argument lists (`entrypoint`, `command`, a health check's `test`, a snapshot's
`save`, `restore` and `remove`) are written `{ "a"; "b" }`.

| Property | Type | Default | Meaning |
|---|---|---|---|
| `image` | Image | required | |
| `containerName` | Name | `<stack>_<service>` | Must be unique |
| `pullPolicy` | `"always"`, `"missing"`, `"never"` | `"missing"` | `always` pulls, then recreates only if the image ID changed |
| `platform` | `linux/amd64`, `arm64`, `arm/v7`, `arm/v6`, `386`, `ppc64le`, `s390x`, `riscv64` | engine | Written as `"linux/arm64"` |
| `entrypoint` | non-empty Listing | image | Replaces the entrypoint; also drops the image command unless `command` is set |
| `command` | non-empty Listing | image | Arguments |
| `workingDir` | absolute path | image | |
| `user` | User | image | |
| `groupAdd` | distinct Listing of ID or group name | none | Supplementary groups |
| `environment` | Mapping | none | Keys are non-empty, without `=` |
| `labels` | Mapping | none | `dill.` keys are reserved |
| `init` | Boolean | engine | Run an init process |
| `tty`, `stdinOpen` | Boolean | off | |
| `stopSignal` | `SIG…` name | image, else SIGTERM | |
| `stopGracePeriod` | whole seconds | engine (10 s) | Time before the kill |
| `logging` | `logging { driver = "…" }` | engine | See below |

`driver` is required: `"json-file"`, `"local"`, `"journald"` or `"none"`. `"json-file"` and `"local"` also take `maxSize` (size), `maxFile` (1 to 1000) and `compress`; the last two need `maxSize`.

```pkl
logging { driver = "json-file"; maxSize = 10.mib; maxFile = 3; compress = true }
```

### Lifecycle

| Property | Type | Default | Meaning |
|---|---|---|---|
| `restart` | `"no"`, `"always"`, `"on-failure"`, `"unless-stopped"` | `"unless-stopped"` | A service that is to end needs `"no"` |
| `restartRetries` | Int ≥ 0 | no limit | Only with `on-failure`; 0 is no limit. Delay and backoff are the engine's |
| `dependsOn` | Mapping of `Dependency`, by service name | none | `dependsOn { ["db"] {} }` |
| `healthcheck` | `HealthCheck` or `false` | image | `false` turns the image's check off |
| `hooks` | `LifecycleHooks` | none | Run [jobs](jobs.md) |
| `snapshot` | [`snapshot { }`](#snapshot) | none | [Save data before an update](data.md#snapshots) |

`Dependency`:

| Property | Default | Meaning |
|---|---|---|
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

A declared check wins over the image's, and `healthcheck = false` never counts as healthy. Dill checks an image-only `HEALTHCHECK` before it changes containers, not in `plan` or `validate`. On Podman only Docker-format images can carry one. A finished `completed` dependency is not rerun unless it failed or changed. Cycles are errors.

Services with no dependency between them start in parallel, at most 4 at a time, and each Dill process pulls at most 2 images at once. `stop` and `down` take at most 4 containers at once, each only after all that depend on it are stopped (`stop`) or removed (`down`). `restart`, `rm` and `teardown`, and a `stop` or `down` without a recipe, go one at a time, dependents first.

`HealthCheck`:

| Property | Default | Meaning |
|---|---|---|
| `test` | required | `test { "pg_isready"; "-U"; "app" }` runs that program; `test = "…"` is a script for the container's shell |
| `interval` | 15 s | Between checks, at least 1 ms |
| `timeout` | 10 s | Longest one check may take, at least 1 ms |
| `retries` | 5 | Failures in a row, at least 1 |
| `startPeriod` | 60 s | Time after start in which failures do not count, at least 1 ms |

`= null` in place of a default leaves it to the engine.

`LifecycleHooks`: `beforeUp` and `afterUp` are by job name, `beforeUp { ["migrate"] {} }`, and take `onChange`: `"create"`, `"replace"` or `"createOrReplace"` (default). `beforeDown` and `afterDown` list job names: `beforeDown { "drain" }`. Jobs of one list run in the order written.

### Mounts, ports, networking

| Property | Type | Default | Meaning |
|---|---|---|---|
| `mounts` | Mapping of mounts, by path in the container | none | See below |
| `shmSize` | size ≥ 1 byte | engine (64 MiB) | `/dev/shm` |
| `readOnlyRootFilesystem` | Boolean | `false` | |
| `ports` | Mapping of `Port`, by a word such as `web` | none | |
| `networks` | Mapping of `NetworkAttachment`, by network name | the stack network | [Networks](networks.md) |
| `network` | `"bridge"`, `"host"`, `"none"` or `{ service = "vpn" }` | unset | In place of `networks`. Only `"bridge"` goes with `ports`. `{ service }` [shares that service's network](networks.md#share-another-services-network) |
| `hostname` | DNS name, ≤ 64 | engine | Not with `"host"` or another service's network |
| `extraHosts` | Listing of `ExtraHost { hostname; address }` | none | `address` is an IP or `"host-gateway"` |
| `dns` | distinct IPs | engine | |
| `dnsSearch`, `dnsOptions` | distinct strings | engine | The three DNS properties exclude `"host"` and another service's network |

A mount's key is its path in the container, absolute and other than `/`. It takes exactly one of `volume`, `bind` and `tmpfs = true`:

```pkl
mounts {
  ["/data"] { volume = "data" }
  ["/config"] { bind = "./config"; readOnly = true }
  ["/tmp"] { tmpfs = true; size = 64.mib }
}
```

| Kind | Value | Other properties |
|---|---|---|
| `volume` | a declared name | `readOnly` (false) |
| `bind` | a host path: absolute, or `./` and `../` relative to the recipe | `readOnly` (false), `propagation`, `relabel`, `expect`, `owner` |
| `tmpfs` | `true` | `size`, `mode` (0 to `0o7777`), `noexec`, `nosuid`, `nodev` (all true) |

A property of another kind is refused. A recipe that amends another turns a volume into a bind with `["/data"] { volume = null; bind = "/srv/data" }`.

- A bind never creates a missing host path; `up` fails. The exception is a paired host, or Brine, shipping the project: it makes the missing folder of a relative `bind`, owned by root.
- `owner { uid = 999; gid = 999 }` gives such a new folder to that user, for an image that does not run as root. Only for a relative `bind`; a folder that is already there is never changed. The plan warns when a container's user is known not to be able to write the folder.
- `propagation` is `private`, `rprivate` (default), `shared`, `rshared`, `slave` or `rslave`. The `shared` and `slave` modes need a shared host mount; rootless Podman may refuse them.
- `relabel = "shared"` or `"private"` gives the source, and all in it, the SELinux label containers may use, as `:z` and `:Z` do in Compose; a private one is for this container alone. Without SELinux it changes nothing. It is refused for folders of the system, such as `/etc`, `/usr`, `/home/NAME` and `/var/lib`, where a new label can stop the host from working. On Docker, a source that is missing when the engine starts the container again by itself is made empty.
- `expect { id = "…"; file = ".dill-storage" }` refuses to use the wrong storage. Needs an absolute `bind`. See [storage markers](data.md#storage-markers).

`Port`: `target` (1 to 65535), `published` (0 to 65535; 0 picks a free port; omitted publishes nothing), `protocol` (`tcp` default, `udp`, `sctp`), `hostIp` (needs `published`). Two services cannot publish the same port and protocol on overlapping addresses; an unset, `0.0.0.0` or `::` address overlaps everything. Nor can one service, except on `0.0.0.0` and `::` together.

`NetworkAttachment`, by a declared network's name or `"default"`: `aliases` (distinct), and fixed `ipv4Address`, `ipv6Address`, `macAddress`. An IP address needs a network with a subnet holding it: a managed one that declares it, or an external one.

### Limits and privileges

| Property | Type | Meaning |
|---|---|---|
| `memLimit` | size ≥ 6 MiB | |
| `memReservation` | size > 0, ≤ `memLimit` | |
| `cpus` | number ≥ 0.01 | Cores, rounded down to 0.00001 |
| `cpuShares` | 2 to 262144 | |
| `cpuset` | CPU numbers and inclusive ranges | `cpuset = "0,2,4-7"` |
| `pidsLimit` | positive, or -1 (unlimited) | |
| `ulimits` | Mapping: name to number or `{ soft; hard }`, as in `["nofile"] { soft = 1024; hard = 65536 }` | -1 is unlimited. Names: `core cpu data fsize locks memlock msgqueue nice nofile nproc rss rtprio rttime sigpending stack` |
| `sysctls` | Mapping | Only `net.*`, `kernel.shm*`, `kernel.msg*`, `kernel.sem`, `fs.mqueue.*`; no `net.*` with `"host"` or another service's network |
| `devices` | Listing of `Device { hostPath; containerPath; permissions }` | `hostPath` under `/dev/`; permissions from `r w m`, default `rwm`. A folder such as `/dev/dri` gives all in it |
| `gpus` | `"all"`, a number from 1 to 128, or Listing of names | NVIDIA only; see [GPUs](#gpus) |
| `capAdd` | distinct capabilities | |
| `capDrop` | distinct capabilities or `"ALL"` | A named capability cannot be in both lists |
| `noNewPrivileges` | Boolean (false) | |
| `privileged` | Boolean (false) | Needs authorization |
| `pidMode` | `"host"` | Shares the host's processes; needs authorization |
| `secrets` | Mapping of `SecretGrant`, by secret name | `secrets { ["db-password"] {} }`; see [secrets](secrets.md) |

`SecretGrant`: `target` (under `/run/secrets/`; `/run/secrets/<name>` unless set), `uid` and `gid` (0), `mode` (`0o400` default, or `0o440`), `variable` (also [set this environment variable](secrets.md#as-a-variable) to the file's content).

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
  ports { ["port-11434"] { target = 11434; published = 11434; hostIp = "127.0.0.1" } }
  mounts { ["/root/.ollama"] { volume = "ollama" } }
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
  ports { ["port-8096"] { target = 8096; published = 8096 } }
  mounts {
    ["/config"] { volume = "jellyfin-config" }
    ["/cache"] { volume = "jellyfin-cache" }
    ["/media"] { bind = "/srv/media"; readOnly = true }
  }
}
```

Compute on AMD (ROCm) needs `/dev/kfd` as well. With rootless Podman `groupAdd` does not help: the user that runs Podman must be able to open the device itself.

## Volume

| Property | Default | Meaning |
|---|---|---|
| `ownership` | `"managed"` | `managed`: Dill creates it. `external`: must exist, never created, labelled or removed |
| `engineName` | `<stack>_<key>` | Name in the engine; required for external |
| `driver`, `driverOptions`, `labels` | none | Managed only. Do not put credentials in options |
| `expect` | none | [Storage marker](data.md#storage-markers) |

See [data](data.md).

## Network

| Property | Default | Meaning |
|---|---|---|
| `ownership` | `"managed"` | `external` must already exist |
| `engineName` | the key (external), `<stack>_<key>` (managed) | Must be unique. Not `bridge`, `host`, `none`, `default` |
| `driver` | bridge | `"bridge"`, `"macvlan"` or `"ipvlan"`, managed only |
| `parent` | none | Host interface; required by `macvlan` and `ipvlan` |
| `mode` | `bridge` (macvlan), `l2` (ipvlan) | macvlan: `bridge`, `private`, `vepa`, `passthru`; ipvlan: `l2`, `l3`, `l3s` |
| `ipv4`, `ipv6` | engine picks | `Subnet { subnet; gateway; ipRange }`, `ipRange` optional; `macvlan` and `ipvlan` need `ipv4`; [own addresses](networks.md#give-a-container-its-own-address-at-home) |
| `internal` | `false` | No outside connectivity; managed only |

## Job

| Property | Default | Meaning |
|---|---|---|
| `image`, `command` | required | `command` is appended to the image's entrypoint; on an image with none its first item is the executable |
| `entrypoint` | image | Non-empty Listing that replaces the image entrypoint; `command` is then its arguments |
| `user`, `environment`, `capDrop`, `noNewPrivileges`, `pullPolicy`, `secrets`, `mounts` | as a service | |
| `dependsOn` | none | Names of services that must run first: `dependsOn { "db" }` |
| `afterJobs` | none | Names of jobs that must finish first |
| `trigger` | `"eachDeployment"` | or `"manual"` |
| `timeout` | none | Per attempt, whole seconds |
| `successExitCodes` | `0` | `= new Listing { 2 }` replaces; `{ 2 }` adds |
| `attempts` | 1 | 1 to 5; only failures are retried |

## Snapshot

A service's `snapshot { }` block.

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
