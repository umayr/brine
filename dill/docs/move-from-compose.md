# Move a Compose stack to Dill

Works for any Compose or Portainer stack; for Podman units see [Quadlet](move-from-quadlet.md). The existing named volumes are reused in place. Dill never adopts a running container: it [replaces the Compose ones](#5-switch) with its own, and there is downtime while it does.

In [Brine](../../README.md), **Stacks → New stack → Paste Compose**, then **Convert**, does the import (steps 1 to 3) in the browser; [back up and switch](../../docs/deploying.md#take-over) there.

With the command line, you need `dill` and `dill-import` on a machine with access to the engine that runs the stack (`make dill` builds both into `bin/`). `dill-import` is offline: it reads one Compose file and writes Pkl.

## 1. Collect

- The Compose file, saved as `compose.yaml`. In Portainer, copy it from the stack's editor.
- The project name it was deployed under (Portainer: the stack name). Here `shop`.
- Its variables, in an `env` file. The recipe reads Compose's `${KEY}` as the [variable](recipe.md#variables) `KEY`, which `dill` takes from `DILL_VAR_KEY`: write each line as `DILL_VAR_KEY=value`, with `KEY` in capitals. Dill does not read Compose's `.env` on its own. Keep this file private.

## 2. Import

```sh
dill-import compose --compose-project shop --pin-volumes compose.yaml > compose.pkl
```

If the file mounts relative paths such as `./data`, add `--project-dir /full/path/of/that/folder`: the folder the Compose file is in, on the engine's host. Its data is there, so they are written as paths in it. Without the flag they are refused.

`--pin-volumes` turns each Compose-managed volume into `ownership = "external"` with its real name (`name:` or `<project>_<key>`), so Dill uses it as it is and can never replace or delete it. `driver`, `driver_opts` and `labels` on such a volume are dropped, with a comment. `-` reads stdin. `--schema URI` changes the `amends` line (default: the newest published schema package).

The recipe is written in the usual [form](recipe.md), with what Compose means where Dill's defaults differ: `restart = "no"` for a service without `restart`, and `null` for the health check times the file leaves out, so the image's or engine's own apply.

If the import fails, it lists every problem it can find with its line. Edit a copy of the Compose file using [what is not converted](#not-converted), import again, and add the missing part to the Pkl by hand.

## 3. Edit `compose.pkl`

The output can contain plaintext values from the Compose file: protect it.

1. Add `name = "shop"` at the top, unless it is already there (it is only copied from a top-level `name:`). Without it, Dill derives a name from the file path.
2. Add `engine = "docker"` or `engine = "podman"` if the host has both. Without it, Dill takes [the one that answers](commands.md#which-engine-dill-talks-to).
3. If something outside the stack refers to a container by name (`shop-web-1`), set `containerName`; Dill's default is `shop_web`.
4. If other stacks join Compose's `shop_default` network, know that Dill's stack network is named `shop`. Declare a network with `engineName = "shop_default"` (external once it exists) and attach it.
5. Move secrets to [secret files](secrets.md) later, not during the move.

## 4. Check

```sh
dill --env-file env -f compose.pkl validate
dill --env-file env -f compose.pkl cutover --compose-project shop
dill --env-file env -f compose.pkl plan
```

`cutover` is read-only, a snapshot of the moment: it checks ports of running containers only and does not inspect images. Always pass `--compose-project`: without it, running containers that hold neither a wanted name nor a wanted port are missed. `--format json` prints `{"ready", "stack", "items": [{"kind", "resource", "status", "detail", "action"}]}`. An item's `status` is `ok`, `action` or `info`; only `action` blocks. The report prints no environment values or secrets. It exits 0 when ready, 3 when actions remain, 2 for bad input, 1 on an engine failure. Before the window, expect actions for the running containers.

| `kind` | What to do |
|---|---|
| `compose-container` | Leave it: `--take-over` stops and keeps it ([step 5](#5-switch)). The report says to remove it; do not yet |
| `foreign-container` | Check who owns it. If it is this app's, `--take-over` sees to it; else set another `containerName` |
| `missing-external-volume`, `missing-external-network` | Create or restore it |
| `unreferenced-compose-volume` | The data volume would be replaced by a new empty one: pin it as external |
| `volume-conflict` | `up` would refuse it: pin it as external to keep the data |
| `network-conflict` | Remove the unused network, or declare it external |
| `port-in-use` | Stop the holder or change the port. Leave a holder that `--take-over` will stop |
| `bind-check` | Check the path exists on the engine host; Dill cannot |

## 5. Switch

Keep the Compose file, and remove nothing until the new stack is proven.

1. **Back up** the volumes and bind-mounted paths. Dill does not back up data.
2. Note each old container's restart policy: `docker inspect -f '{{.Name}} {{json .HostConfig.RestartPolicy}}' shop-web-1 shop-db-1`.
3. Run `cutover` again. It lists what still has to change in the engine, such as the running Compose containers, which `--take-over` sees to. One exception: if the recipe declares a subnet, Compose's network has to go first, as its subnet is refused while that exists. Stop and remove the app through its owner, keeping the volumes, and remove that network. To go back then, run `down` as [below](#go-back) and deploy the Compose stack again.
4. Deploy, and check the application and its data:

```sh
dill --env-file env -f compose.pkl up --take-over
dill --env-file env -f compose.pkl ps
```

`--take-over` lists the containers that hold the recipe's services and asks. Where it cannot ask, name them all: `--take-over=shop-web-1,shop-db-1`. It stops them, renames them `NAME.dill-taken-over`, switches their restart policy off and starts Dill's. If those are not healthy, the old ones come back. Volumes are used as they are: each one a container writes must be mounted at the same path in its service, or the take-over is refused. Plain `up` is refused while the old ones run, and a stopped one with restart policy `always` counts as running: take it over or change its policy. A second copy of a service under another name is held too ([rules](../../docs/deploying.md#take-over)). A killed run is finished with [`dill recover`](lifecycle-failures.md#up---rollback). [What it will not take over](../../docs/deploying.md#take-over).

Pass `--env-file` on every later command too. A privileged service also needs `up --allow-privileged --engine-socket …` ([rules](recipe.md#limits-and-privileges)).

### Go back

```sh
dill --env-file env -f compose.pkl down
# then for each old container, what others depend on first
docker rename shop-db-1.dill-taken-over shop-db-1
docker update --restart unless-stopped shop-db-1   # the policy you noted
docker start shop-db-1
```

Without the `update`, the container stays down after a reboot. Dill does not change external volumes, so the data is there, including writes made under Dill. `down` keeps Dill's networks; remove them when nothing uses them. Never run both against the same data.

### When the new stack is proven

Remove the old containers, `docker rm shop-db-1.dill-taken-over`: **not the volumes**.

## Rehearse beside the live stack

Run a second copy with `-p copy` on every command, from its own directory:

- Import **without** `--pin-volumes`, or both copies write the live data. Managed volumes start empty; restore a backup into them if needed.
- Point bind mounts at other directories.
- Change or remove published ports.
- Remove or rename `containerName`, fixed network names and external networks or volumes.

Then `dill -p copy -f copy.pkl up`, test, `down`. The copy's volumes and network remain; remove them yourself.

## Interpolation

`${VAR}` becomes a [variable](recipe.md#variables), read at deploy time; values are not written into the file. It works in `image`, `environment` and label values, `user`, `command` and `entrypoint` items, `healthcheck.test`, and in:

- **Ports:** a whole host port, container port or host address, such as `"${PORT:-8080}:80"`. The port must be a number, written `dill.variable("PORT", 8080)`.
- **Mount sources:** `${DIR}:/data`, `${DIR:-./config}/app:/config` or `./config/${NAME}:/config`. The result must be a path starting with `/` or `./`, without `..`. Compose would take a bare word as a volume name; here it is an error.

A variable's name is capital letters, digits and `_`. Another name is spelled that way (`db_host` becomes `DB_HOST`), and the recipe says so. In Brine these are the Variables tab, which is not for passwords: move those to [secret files](secrets.md), whose [`variable`](secrets.md#as-a-variable) field gives the app the same variable.

| Compose | In the recipe | If unset | If empty |
|---|---|---|---|
| `${V}`, `$V` | `dill.required("V")` | **error** (Compose would use empty) | empty |
| `${V:?msg}`, `${V?msg}` | `dill.required("V")` | **error**, without `msg` | empty (Compose refuses `:?`) |
| `${V:-d}`, `${V-d}` | `dill.variable("V", "d")` | `d` | empty (Compose uses `d` with `:-`, as a mount source still does) |
| `${V:+a}` | a local function | empty | empty |
| `${V+a}` | a local function | empty | `a` |

`$$` is a literal `$`. Nesting goes four levels. Containers carry the resolved values, so `inspect` shows them. `plan` redacts environment values but shows command arguments and labels.

## Env files

In Brine, **Convert** asks for each file `env_file` names; `dill-import` does not read them. Each name stays the service's environment key and reads a variable of the stack; no value is written into the recipe. As in Compose, `environment` wins over `env_file`, a later file over an earlier one, and only `.env` also fills in `${...}`. A variable is named after the key in capitals. Where that name already holds another value, or is one the Compose file reads and `.env` does not set, it is named after the service too, and the recipe says so.

A key with an empty value is left unset, unless the recipe takes empty and unset differently.

Lines are read as `[export ]NAME=value`, unquoted, `'single'` or `"double"` quoted, with `#` comments; double quotes take `\\`, `\"`, `\n`, `\r` and `\t`. What Compose might read differently is refused with its line: a `$` outside single quotes, a value over several lines, a name without `=`, other escapes. `format` is not supported.

## What converts differently

| Compose | Dill |
|---|---|
| No `restart` | `restart = "no"`: Dill's default is `unless-stopped` |
| Health check times left out | `null`, so the image's or engine's apply, not Dill's 15s, 10s, 5 and 60s |
| `depends_on` list or `service_started` | `started` |
| `service_healthy`, `service_completed_successfully` | `healthy`, `completed` |
| `restart: true` on a dependency | `onReplace = "restart"`, acted on only when `up` replaces the dependency |
| A completed one-shot service | **Not rerun** by the next `up` unless it changed. Make per-deploy work a [job](jobs.md) |
| Missing bind source | **`up` fails**; Compose creates the directory |
| `restart: on-failure:3` | `restart` and `restartRetries` |
| `network_mode: service:x` | `network { service = "x" }` |
| `network_mode: host`, `none` | `network` |
| `tmpfs:` | A mount with `tmpfs = true` |
| Number or boolean in `environment` or `labels` | The text Compose passes: `1.10` becomes `1.1` and `0777` becomes `511`, each with a comment |
| Anchors, aliases, merges (`<<`) | Written out in each place; top-level `x-` blocks are dropped |
| `healthcheck.disable: true`, `test: ["NONE"]` | `healthcheck = false` |
| Relative bind, new stack | Kept relative to the recipe. A missing folder is made empty, so put a file the app reads there first |
| Relative bind, running stack | An absolute path under `--project-dir` |
| `~/data` as a bind source | The variable `HOME_FOLDER` and `/data`: set it to that folder's full path on the target |
| `KEY` or `KEY:` without a value in `environment` | The variable `KEY` |
| A port without a host port | `published = 0`: the engine picks a free port |
| Port ranges, up to 100 ports | One `Port` each |
| Long-form ports | The same `Port`; `name`, `mode` and `app_protocol` do nothing here and are dropped |
| `z` and `Z` of a bind mount, `bind.selinux` | [`relabel`](recipe.md); dropped with a comment for a system folder such as `/etc` and for a volume |
| `links` | `dependsOn`, with a comment. Services reach each other by name; an alias in `service:alias` is not made |
| Shell-form `command` and `entrypoint` | Split into words without a shell. A quoted `${V}` stays one argument |
| `deploy.resources.limits` `memory` and `cpus` | `memLimit` and `cpus` |
| `gpus`, `deploy.resources.reservations.devices`, a CDI `nvidia.com/gpu=…` device | [`gpus`](recipe.md#gpus), for one request with the `nvidia` driver. Capabilities beyond `gpu` become `NVIDIA_DRIVER_CAPABILITIES` |
| `runtime: nvidia` beside GPUs | Dropped: `gpus` does it |
| `privileged`, dangerous `cap_add`, `pid: host` | Converted; still need authorization at `up` |

Other supported fields, volumes and networks convert to their [Dill properties](recipe.md). [Engine limits](capabilities.md) still apply.

## Left out

These are left out, and a comment in the recipe names the service, the key and its line. Read each: some have a property in the [recipe](recipe.md) or a [job](jobs.md) that does it.

- `profiles`: the service is always deployed with the others. Remove a service you only start by hand.
- `expose`, `scale`, `develop`, `attach`, `annotations`, `domainname`, `external_links`, `mac_address` of a service, `pull_policy`, `storage_opt`, `x-` fields of a service
- `deploy`, except its memory and CPU limits and GPUs
- `blkio_config`, `cpu_count`, `cpu_percent`, `cpu_period`, `cpu_quota`, `cpu_rt_period`, `cpu_rt_runtime`, `mem_swappiness`, `memswap_limit`, `oom_kill_disable`, `oom_score_adj`
- `healthcheck.start_interval`; `logging` with a driver other than `json-file`, `local`, `journald` and `none`
- `priority` and `gw_priority` of a service's network; `labels` and `attachable` of a network

## Not converted

The import fails on any of these, because leaving them out could lose data or change what runs or who can reach it.

| Compose | Instead |
|---|---|
| `build` | Build and push an image first |
| `env_file` in `dill-import` (Brine [converts it](#env-files)) | `environment`, `--env-file`, or [secret files](secrets.md) |
| `secrets`, `configs` | `environment`, `--env-file`, or [secret files](secrets.md) |
| `extends`, `include`, `x-` fields inside a setting | Flatten into one file by hand |
| `post_start`, `pre_stop` | Remove; use [jobs](jobs.md) |
| `deploy` limits that differ from `mem_limit` and `cpus` | Keep one of them |
| `volumes_from`, other unknown keys | Remove |
| `~user` bind sources; for a new stack, ones leading outside its folder or `.` itself | Absolute paths, or a folder such as `./data` |
| Volume option `nocopy`; anonymous volumes | Declared volume or short-form bind |
| Ports on an IPv6 address; a range of host ports for one container port | `"HOST:CONTAINER[/udp]"`, optionally with an IPv4 address first |
| Network `driver_opts`, `ipam` options and `aux_addresses`, non-bridge drivers, a configured `default` | Declare an external network made with the engine, or write a [macvlan or ipvlan network](networks.md#give-a-container-its-own-address-at-home) in the recipe |
| `network_mode: container:…` or other modes; a `service:` consumer with ports, networks, hostname or DNS settings, or privileged | Set ports on the owner |
| Empty `entrypoint` or `command` | A list |
| Unquoted `${VAR}` or `; & \| < > ( )` in a string `command` or `entrypoint` | A list, or quote the variable |
| `service_healthy` on a disabled check | Remove it |
| Dates in `environment` | In quotes |
| `security_opt` other than `no-new-privileges` | Remove |
| `cap_add: [ALL]`; other CDI `devices` | List capabilities; use `/dev/` paths |
| Other `runtime`s; GPUs of another driver, with `options` or in more than one request; `runtime: nvidia` without GPUs | Remove; add [`gpus`](recipe.md#gpus) or `devices` to the recipe |
| `$` in mount targets and options, limits, durations, `restart`, names or keys | Literal values |
| `depends_on` entries without `condition` (mapping form) | Add it |
| `pid` other than `host` | Remove |
| `${V+…}` or `${V:+…}` holding a `${W?…}` | Give `W` a default, or write it by hand |

The input must be one YAML document of at most 1 MiB. Conversion does not prove the same runtime behavior: read the plan.
