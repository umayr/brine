# Commands

```
dill [global flags] <command> [command flags] [services]
```

`dill` alone prints the help and changes nothing. Put command flags before service names: parsing stops at the first one (`job` also takes them after the name).

## Global flags

Most commands also accept the first six after the command name.

| Flag | Default | Meaning |
|---|---|---|
| `-f PATH` | `compose.pkl` | Recipe file. `-` is refused |
| `-p NAME` | recipe's `name` | Stack name |
| `--engine podman\|docker` | recipe's `engine` | [Without either](#which-engine-dill-talks-to), the one that answers |
| `--engine-socket PATH` | [see below](#which-engine-dill-talks-to) | Absolute path or `unix:///path` |
| `--network-range CIDR` | `10.213.0.0/16` | Where a new network gets addresses [when the engine has none left](networks.md#when-the-engine-has-no-address-range-left) |
| `--env-file PATH` | none | Load `KEY=value` lines; the process environment wins |
| `--timeout DUR` | `5m` | How long to wait for readiness. A pull has the longer of this and 1 h |
| `--force-recreate` | off | Recreate unchanged containers |
| `--quiet` | off | No progress output |
| `--dry-run` | off | Say what would change |
| `-y`, `--yes` | off | Answer yes to confirmations |
| `-v` … `-vvvv`, `-v=N` | off | Debug logs; `-vv` adds the caller, `-vvv` and more add timestamps |

## Deploy and remove

| Command | Flags | Does |
|---|---|---|
| `up [service…]` | `--prune`, `--no-prune`, `--no-deps`, `--rollback`, `--take-over[=names]`, `--pull always\|missing\|never`, `--skip-snapshots a,b`, `--allow-privileged`, `--force-recreate`, `--timeout`, `--secrets-dir`, `--min-free-disk`, [host defaults](#host-defaults), `--quiet`, `--dry-run` | Create or update |
| `plan` | `--prune`, `--format text\|json`, `--secrets-dir`, [host defaults](#host-defaults) | Show what `up` would do; exit 1 if anything would change |
| `diff` | as `plan` | Same, but services left out of the recipe show as removals even without `--prune`; exit 0 on drift |
| `down [service…]` | `--quiet`, `--dry-run` | Stop and remove containers; keeps networks and volumes |
| `teardown` | `--delete-volumes`, `--force`, `--yes`, `--dry-run` | Remove containers, images and the stack's networks. Asks first |
| `rm [service…]` | `--yes`, `--dry-run` | Remove stopped containers. Asks first |
| `stop [service…]` | `--quiet`, `--dry-run` | Stop, keep containers |
| `start [service…]`, `restart [service…]` | `--no-deps`, `--timeout`, `--secrets-dir`, `--quiet`, `--dry-run` | Start existing containers; dependencies included unless `--no-deps` |
| `pull` | `--min-free-disk`, `--quiet`, `--dry-run` | Pull all service images. `--dry-run` names what it would pull, downloads nothing and checks no disk |
| `job NAME` | `--retry`, `--secrets-dir` | [Run a job](jobs.md) |
| `recover` | `--previous` or `--current` | [Finish an interrupted `up --rollback`](lifecycle-failures.md#up---rollback) |

- **A full disk stops a deploy.** `up` and `pull` refuse when the disk that holds the engine's data has less than `--min-free-disk` free (default `2g`; `0` checks nothing). Where Dill cannot read the free space, such as beside an engine in a virtual machine, it says so and goes on.
- **Pruning is opt-in.** `up` keeps containers of services you removed from the recipe; `plan` names them. Check `plan --prune` before `up --prune`. Orphans are removed before the services start, and a later failure does not bring them back. A partial `up` prunes nothing else.
- `teardown --force` removes the recipe's image tags even if other tags name the image. Images a container uses stay. [What teardown deletes](data.md#delete-a-stacks-data).
- `down`, `stop` and `rm` without service names work from container labels if the recipe does not load: pass `-p`, and `--engine` if Dill cannot tell.

### Host defaults

Limits for services and jobs whose recipe sets none. All are off unless given, and a recipe's own value always wins.

| Flag | Sets |
|---|---|
| `--default-memory-percent 25` | `memLimit`, as 5 to 95 percent of the host's memory, rounded down to a multiple of 64 MiB (at least 64 MiB). Not used when the engine reports no memory or cannot limit it, or for a service that reserves more |
| `--default-pids-limit 500` | `pidsLimit` |
| `--default-log-size 10m`, `--default-log-files 3` | `logging` size and file count, when the engine's driver writes log files (`json-file`, `local`, Podman's `k8s-file`; Podman takes no file count) |

`up`, `plan`, `diff`, `job`, `down` and `teardown` take them. Turning one on, off or changing it recreates the containers it concerns at the next `up`, so pass the same flags every time: an `up` without them plans the limits away. Jobs get them on their containers, which does not make a finished job run again.

## Inspect

| Command | Flags | Does |
|---|---|---|
| `ps` | `--all`, `--format` | Containers; `--all` adds missing services |
| `status` | `--format` | Stack summary |
| `stacks`, `ls` | `--engine`, `--format` | All Dill stacks on one engine; pass `--engine` where both Docker and Podman answer |
| `logs [service]` | `--follow`, `-n`/`--tail N`, `--since`, `--timestamps`, `--no-prefix` | |
| `wait [service…]` | `--timeout` | Block until ready |
| `port SERVICE [PORT]` | `--format` | Published ports |
| `top SERVICE [args…]` | | Processes |
| `exec SERVICE [command…]` | | Run in the container; default `sh` |
| `cp SERVICE:PATH HOST` or `cp HOST SERVICE:PATH` | | Copy files |
| `images`, `volumes` | `--format` | Images in the recipe; volumes the stack owns |
| `doctor` | `--format` | Check Pkl, recipe and engine; exit 1 on a failed check |
| `caps` | `--engine` (podman), `--format json` | [Engine limits](capabilities.md), no host contact |
| `diagnostics` | `--output FILE.tar.gz`, `--include-logs SERVICE`, `--since` | [Support bundle](#diagnostics-bundle) |

`exec`, `top` and `cp` need the engine's CLI and act only on containers the stack owns. `-f` is always the recipe file, so follow logs with `--follow`. `--format` takes `text` (default) or `json`; see [machine output](machine-output.md).

## Recipe and tool

| Command | Flags | Does |
|---|---|---|
| `init` | `--dry-run` | Write a starter recipe; never overwrites |
| `validate` | `--format text\|json\|operation-v1`, `--stdin` | Check the recipe without an engine. `--stdin` resolves imports beside `-f`, which must be writable |
| `config` | `--format json\|yaml` (json), `--show-env` | Resolved recipe; environment values show as `[redacted]` without `--show-env` |
| `catalog` | `--format json` | [What the stack exposes](catalog.md) |
| `fmt` | `--stdin` | Format the recipe in place |
| `lock` | `--update NAME`, `--file PATH` | [Pin images](#pin-images) |
| `cutover` | `--compose-project NAME`, `--format` | [Check a move from Compose](move-from-compose.md) |
| `secrets requirements\|status\|write\|remove` | see [secrets](secrets.md) | Secret files |
| `coordination inspect\|acknowledge` | see [below](#host-deploy-records) | Old operation records |
| `licenses` | | Licence and notice texts of the Pkl Dill runs |
| `version` | `--format` | |

`dill NAME` runs an executable `dill-NAME` from `PATH` if there is no built-in command of that name. It must be the first argument, gets no global flags, and runs with your permissions: install only what you trust.

## Which engine Dill talks to

Docker or Podman, first match:

1. `--engine`
2. The recipe's `engine`
3. With an explicit socket (`--engine-socket`, `DILL_ENGINE_SOCKET`): the one that answers there
4. The one that answers on this machine
5. If both answer: the one that already has something of the stack, be it a container, a volume or a network

If neither or both have something of it, Dill refuses: write `engine = "…"` in the recipe. If none answers, the error names the addresses that were tried. Only an address without a socket counts as no engine. One that refuses the connection is a stopped engine, and it, like one that fails in another way (`permission denied`), may have the stack: Dill refuses, and says which one does not answer. `plan`, `up --dry-run` and `status` say which one was taken. `validate`, `config`, `fmt` and the other commands that need no engine look for none.

Socket, first match:

1. `--engine-socket`
2. `DILL_ENGINE_SOCKET` (an `--env-file` can set it)
3. Docker: `DOCKER_HOST` and the usual Docker variables. Podman: `PODMAN_SOCKET`, else the platform's default socket; on macOS, `CONTAINER_HOST` if machine discovery fails

With an explicit socket, `exec`, `top` and `cp` use it too and ignore `DOCKER_HOST`, `DOCKER_CONTEXT`, `CONTAINER_HOST` and their TLS settings. Dill never falls back to another socket. An empty or non-local value is an error. A socket path does not prove which daemon or host is behind it.

Dill does not read Docker contexts (`docker context use`, `DOCKER_CONTEXT`): without an explicit socket or `DOCKER_HOST`, it talks to the default socket: on Linux with Podman, `/run/podman/podman.sock` as root and the user's own otherwise. Check which engine that is before a command that removes anything.

## Sharing a host with a deploy agent

A program that deploys through Dill, such as Brine's agent, leaves a marker on the engine: an empty volume `dill-state-<hash>` naming its state folder. While a marker exists, `up`, `down`, `teardown`, `stop`, `start`, `restart`, `rm`, `recover` and `job` take that folder's lock for the stack. They wait up to `--timeout` if the agent holds it, and the agent reports the stack busy while the command holds it. Read-only commands, `pull` and `--dry-run` take no lock.

The command refuses when the folder is missing, unreadable, owned by another user or not the one the marker names (for example a Mac CLI against a VM engine). Run it on the engine's host as the folder's owner, or deploy through Brine. Markers naming different folders are refused too: remove the unused ones with `docker volume rm` (or `podman volume rm`).

If an agent deploy of the stack ended **unknown**, the command warns, names the request and continues. Brine refuses that stack until someone presses **Unblock** there.

`docker volume prune -a` removes the marker; until the agent recreates it, the CLI runs without the lock.

## Pin images

```sh
dill -f compose.pkl lock              # write dill.lock beside the recipe
dill -f compose.pkl lock --update web # refresh one service or job
```

`lock` pins services and jobs to registry digests; it deploys nothing. Review and commit `dill.lock`. A stale, missing or extra entry is an error, so keep the file with the recipe; without it, tags apply. If a pinned digest is gone from the registry and not local, deployment fails. A lock pins images, not data. A leftover `dill.lock.reservation` means another run is active or died: check, then delete it.

**Private registries.** Dill takes no registry credentials. Pull each locked `repository@sha256:…` with the engine's own CLI and login, on the same socket and account, then run `dill up --pull never`. A missing image fails before anything is removed.

## Diagnostics bundle

```sh
dill -f compose.pkl diagnostics --output report.tar.gz --include-logs web --since 15m
```

Writes a new owner-only file with versions, service states, health and plan counts; no environment values, project files or credentials. Logs are off unless named: at most 8 services, 200 lines and 256 KiB each, `--since` up to 24 h. **Logs can contain secrets; review before sharing.** If the plan needs a secret file that is missing or unsafe, the report names it and has no plan counts.

## Host deploy records

Dill refuses agent operations on a stack whose state folder holds an unresolved, malformed or unreadable record from the removed `dill operation` command. Check what really happened on the engine, then:

```sh
dill coordination inspect --state-dir DIR --daemon-id ID --stack STACK
dill coordination acknowledge --state-dir DIR --daemon-id ID --stack STACK \
  --operation-id op_ID --inspected
```

`--target-id` takes a recorded fingerprint instead of `--daemon-id`. For a resource shared between stacks use `--resource-kind` and `--resource-name` instead of `--stack`. `--timeout` (5s) bounds the lock wait. Nothing is replayed or repaired. Never edit files in the folder while anything uses it.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success (also `diff` with drift) |
| 1 | Failure; `plan` found changes; `doctor` found problems; Pkl could not evaluate the recipe |
| 2 | Usage error or invalid configuration |
| 3 | `cutover` found actions to take |
| 130 | `logs` was interrupted |

## Environment variables

| Variable | Meaning |
|---|---|
| `DILL_ENGINE_SOCKET` | Engine socket |
| `DILL_SECRETS_DIR` | Root of secret files |
| `DILL_PKL_PATH` | Pkl binary to use; not version-checked |

A released `dill` holds its pinned Pkl. Without `DILL_PKL_PATH` it uses that one and nothing else: it is unpacked to `$XDG_DATA_HOME/dill/<version>/pkl` (default `~/.local/share`), checked against the pinned sum at every start, and written again if it differs. Copies of older versions that `dill` unpacked there are removed once no `dill` runs them. The folder must allow programs to run.

A `dill` built from source uses `pkl` on `PATH`, else downloads the pinned version (checksum verified) to the same place. `dill doctor` names the Pkl in use. `DILL_PKL_SHA256*` and `DILL_ALLOW_UNVERIFIED_PKL_DOWNLOAD` are errors. An `--env-file` cannot set `DILL_PKL_PATH`.
