---
title: Dill commands
description: Every dill command and flag, how it picks an engine, image pins, secret files and jobs.
---

Look up any command of `dill`, with its flags and defaults.

```sh
dill [global flags] <command> [command flags] [services]
```

`dill` alone prints help. Put flags before service names; `dill job` also takes them after the name.

## Global flags

| Flag | Default | Meaning |
|---|---|---|
| `-f PATH` | `compose.pkl` | Recipe file |
| `-p NAME` | the recipe's `name` | Stack name |
| `--engine` | the recipe's `engine` | `docker` or `podman` |
| `--engine-socket PATH` | the usual socket | Absolute path or `unix:///path` |
| `--network-range CIDR` | `10.213.0.0/16` | Addresses for a new network when the engine has none left |
| `--env-file PATH` | none | `KEY=value` lines. The environment wins |
| `--timeout TIME` | `5m` | Wait for services to be ready. A pull gets the longer of this and 1 h |
| `--force-recreate` | off | Replace unchanged containers too |
| `--quiet` | off | No progress |
| `--dry-run` | off | Say what would change, and change nothing |
| `-y`, `--yes` | off | Answer yes to questions |
| `-v` to `-vvvv` | off | Debug logs |

Most commands also take the first six after their name. `--quiet`, `--dry-run` and `--yes` also go after a command that changes containers.

`cp`, `exec`, `diagnostics`, `secrets write` and `secrets remove` refuse `--dry-run`.

## Deploy and remove

:::danger
`dill teardown --delete-volumes` deletes the stack's data for good, even a volume that a stopped stack shares. Back up first.
:::

| Command | Flags | Does |
|---|---|---|
| `up` | `--prune`, `--no-prune`, `--no-deps`, `--rollback`, `--take-over[=names]`, `--pull always\|missing\|never`, `--skip-snapshots a,b`, `--allow-privileged`, `--force-recreate`, `--timeout`, `--secrets-dir`, `--min-free-disk`, host defaults | Creates or updates |
| `plan` | `--prune`, `--format text\|json`, `--secrets-dir`, host defaults | Shows what `up` would do. Exit 1 if anything would change |
| `diff` | as `plan` | Also shows services left out of the recipe as removals. Exit 0 |
| `down` | | Stops and removes containers. Keeps volumes and networks |
| `teardown` | `--delete-volumes`, `--force`, `--yes` | Removes containers, images and the stack's networks. Asks first |
| `rm` | `--yes` | Removes stopped containers. Asks first |
| `stop` | | Stops, keeps containers |
| `start`, `restart` | `--no-deps`, `--timeout`, `--secrets-dir` | Starts existing containers, with what they depend on |
| `pull` | `--min-free-disk` | Pulls all images |
| `recover` | `--previous` or `--current`, `--timeout` | [Finishes an interrupted rollback](/dill/failures/#recover-after---rollback) |

`stop` and `down` take up to four containers at once.

`up` keeps containers of services you took out of the recipe. Read `plan --prune` before `up --prune`. `up` and `pull` refuse when the engine's disk has less than `--min-free-disk` free: `2g` by default, `0` to skip.

### Host defaults

These set limits only where the recipe has none. They work with `up`, `plan`, `diff`, `job`, `down` and `teardown`.

| Flag | Sets |
|---|---|
| `--default-memory-percent` | Memory limit, 5 to 95 percent of the host's |
| `--default-pids-limit` | Most processes |
| `--default-log-size`, `--default-log-files` | Log rotation, such as `10m` and `3` |

Pass the same ones every time: an `up` without them removes the limits.

## Look

| Command | Flags | Does |
|---|---|---|
| `ps` | `--all`, `--format` | Containers |
| `status` | `--format` | Summary of the stack |
| `stacks`, `ls` | `--engine`, `--engine-socket`, `--format` | All Dill stacks on one engine |
| `logs [service]` | `--follow`, `--tail N`, `--since`, `--timestamps`, `--no-prefix` | Logs |
| `wait` | `--timeout` | Waits until ready |
| `port SERVICE [PORT]` | `--format` | Opened ports |
| `top SERVICE` | | Processes |
| `exec SERVICE [command]` | | Runs in the container; `sh` by default |
| `cp SERVICE:PATH HOST` | | Copies files, either way |
| `images`, `volumes` | `--format` | Images of the recipe, volumes of the stack |
| `doctor` | `--format` | Checks Pkl, recipe and engine |
| `caps` | `--engine`, `--format json` | Engine limits |
| `diagnostics` | `--output FILE.tar.gz`, `--include-logs SERVICE`, `--since` | Writes a support file |

The support file holds no environment values or credentials. Logs you include can hold secrets, so read them before you share it.

## Recipe and tool

| Command | Flags | Does |
|---|---|---|
| `init` | | Writes a starter `compose.pkl` |
| `validate` | `--format text\|json\|operation-v1`, `--stdin` | Checks the recipe without an engine |
| `config` | `--format json\|yaml`, `--show-env` | The evaluated recipe. Values are hidden without `--show-env` |
| `catalog` | `--format json` | What the stack exposes, for proxies and monitors |
| `fmt` | `--stdin` | Formats the recipe |
| `lock` | `--update NAME`, `--file PATH` | [Pins images](#pin-images). `dill --dry-run lock` writes nothing |
| `cutover` | `--compose-project NAME`, `--format` | [Checks a move from Compose](/dill/from-compose/) |
| `import` | | Runs `dill-import` |
| `secrets requirements\|status\|write\|remove` | `--secrets-dir`, and see [secret files](#secret-files) | Manages secret files |
| `job NAME` | `--retry`, `--secrets-dir`, host defaults | [Runs a job](#jobs) |
| `coordination inspect\|acknowledge` | `--state-dir`, `--daemon-id` or `--target-id`, `--stack` or `--resource-kind` and `--resource-name`, `--operation-id`, `--inspected`, `--timeout` | Clears an old record that blocks a state folder |
| `licenses`, `version` | `version --format` | |

Another word, such as `dill notes`, runs `dill-notes` from your `PATH` with your rights. Install only what you trust.

## Privileged services

A service with full host rights needs both flags, on a local rootful engine:

```sh
dill up --allow-privileged --engine-socket /run/podman/podman.sock
```

Do not put them in unattended jobs.

## Which engine Dill uses

1. `--engine`, else the recipe's `engine`, else the engine that answers.
2. If Docker and Podman both answer, the one that already has something of the stack. Else Dill refuses.

The socket is `--engine-socket`, else `DILL_ENGINE_SOCKET`, else `DOCKER_HOST` or `PODMAN_SOCKET`, else the default. Dill does not read Docker contexts, so check your engine before you remove anything.

## Pin images

`dill lock` writes each image's exact digest to `dill.lock`. Keep it with the recipe; a stale lock is an error. Dill takes no registry login: pull a private image with the engine, then run `dill up --pull never`.

## Secret files

```sh
dill secrets requirements -f compose.pkl -p notes
dill secrets write -p notes --name db-password --uid 999 --gid 999 --mode 0400 < password.txt
dill secrets status -f compose.pkl -p notes
dill secrets remove -p notes --name db-password
```

Files are `<root>/<stack>/<name>`, default root `/var/lib/dill/secrets`. They are not encrypted, so keep them out of backups. Secrets need a rootful engine.

## Jobs

```sh
dill job migrate
dill job migrate --retry
```

The services it depends on must already run. A job whose last run waits for another try is refused. `--retry` is for an [unknown outcome](/dill/failures/#rerun-a-job). Read the last run with `docker logs` on its `dill-job-…` container.

## Variables and exit codes

| Variable | Meaning |
|---|---|
| `DILL_ENGINE_SOCKET` | Engine socket |
| `DILL_SECRETS_DIR` | Folder of secret files |
| `DILL_PKL_PATH` | Another Pkl program |
| `DILL_VAR_NAME` | The recipe's variable `NAME` |

See [what each exit code means](/dill/output/#exit-codes).

## On a host that Brine uses

A deploying Brine leaves an empty volume `dill-state-…` on the engine. While it is there, `dill` commands that change a stack wait for Brine's lock.

:::caution
Do not run `docker volume prune -a`, which removes that marker.
:::

Run those commands on the engine's host as the owner of Brine's state folder, often with `sudo`.

<details>
<summary>What teardown and down leave, or need</summary>

`--delete-volumes` deletes only volumes that the recipe names, that Dill made for this stack and that no container has. External volumes, folders and volumes with driver options stay. `--force` also removes the recipe's image tags when an image has other tags.

Without service names, `down`, `stop` and `rm` work even if the recipe does not load. Pass `-p`, and `--engine` when Dill cannot tell which engine.

</details>

<details>
<summary>Make a secret file yourself</summary>

It must be a normal file of 1 to 65536 bytes, with the owner and mode the recipe asks. Its path has no links, in folders only root or your user can change. `write` and `remove` refuse files they did not write. Under `/run`, files are gone after a reboot. Writing for another user needs root.

</details>
