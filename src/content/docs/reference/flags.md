---
title: Flags
description: Every flag of the Brine server, the host agent and brinectl, with its default.
---

Look up any flag of `brine`, `brine agent` and `brinectl`.

- To turn a flag off, write `--flag=false`, with the `=`.
- A default of "Settings" means an owner switches it in the page.
- A flag or the [settings file](/reference/settings-file/) fixes it instead. A flag wins.

## Server

| Flag | Default | Meaning |
|---|---|---|
| `--port` | `8080` | HTTP port |
| `--bind` | `127.0.0.1` | IP address to listen on |
| `--data-dir` | `~/.brine` | Where Brine keeps everything. One Brine for each folder |
| `--settings` (`BRINE_SETTINGS`) | none | [Settings file](/reference/settings-file/) |
| `--engine` | `docker` | `docker` or `podman` |
| `--engine-socket` | found for the engine | Such as `unix:///var/run/docker.sock` |
| `--secrets-dir` | `/var/lib/dill/secrets` | Secret files |
| `--secret-providers` | none | File that connects [Vault or Infisical](/reference/secret-stores/) |
| `--keep-images` | `2` | Replaced images kept for each service, to go back to. `0` keeps none |
| `--network-range` | `10.213.0.0/16` | Private IPv4, `/8` to `/24`, for new networks when the engine has no addresses left |
| `--console` | off, Settings | Console on Brine's own host. Needs HTTPS or loopback |
| `--agent-image` | this release's | Image for agents on other hosts |

## Sign-in

| Flag | Default | Meaning |
|---|---|---|
| `--auth-user` (`BRINE_AUTH_USER`) | stored, or `admin` | Owner's user name |
| `--auth-password` (`BRINE_AUTH_PASSWORD`) | made at first start | Owner's password |
| `--api-token` (`BRINE_API_TOKEN`) | made at first start | Token of the [API](/reference/api/) |
| `--session-ttl` | `12h` | How long a sign-in lasts |
| `--secure-cookies` | off | Use when you serve over HTTPS |
| `--trusted-proxy` | none | Proxy address or range whose `X-Forwarded-For` and `X-Forwarded-Host` are believed. Can repeat |
| `--public-url` | none | Address people open, for passkeys and a provider |
| `--no-auth` | off | No sign-in, for development. Refused unless `--bind` is a loopback address |
| `--oidc-issuer` | off | Provider's address. Turns on [sign-in through it](/access/provider/) |
| `--oidc-client-id` | none | Brine's client ID there |
| `--oidc-client-secret-file` | none | File, mode 0600, with the client secret |
| `--oidc-owner-group`, `--oidc-deployer-group`, `--oidc-viewer-group` | none | Provider groups for the roles |
| `--oidc-groups-claim` | `groups` | Claim that lists groups |

## Time, history and alerts

| Flag | Default | Meaning |
|---|---|---|
| `--request-timeout` | `30s` | Ordinary requests |
| `--deploy-timeout` | `30m` | Deploy, teardown and Git commands |
| `--webhooks-enabled` | on, Settings | Events and signed requests of [webhooks](/automation/webhooks/) |
| `--webhooks-max-pending` | `10000` | Waiting deliveries, up to 100000 |
| `--webhooks-retention` | `168h` | History kept, 24h to 2160h |
| `--webhooks-allow-private-cidr` | none | Private subnet that may receive. Can repeat |
| `--audit-dir` | `<data-dir>/audit` | Audit log folder |
| `--audit-max-bytes` | 4 MiB | 64 KiB to 32 MiB. The oldest entries go first |
| `--metrics` | off, Settings | `GET /metrics` for Prometheus |
| `--metrics-history-enabled` | on, Settings | Host charts |
| `--metrics-history-dir` | the data folder | Existing folder for the chart database |
| `--metrics-history-max-pages` | no limit | Stop recording at this many 4 KiB pages |

## Backups of Brine

| Flag | Default | Meaning |
|---|---|---|
| `--backup-dir` | `<data-dir>/backups` | Folder for snapshots of Brine. `""` turns them off |
| `--backup-interval` | `24h`, Settings | At least `1m`. `0` is by hand only. With `--backup-dir` and `--backup-keep` set and no interval, by hand |
| `--backup-keep` | `7`, Settings | Snapshots kept |

## Do one thing and exit

| Flag | Meaning |
|---|---|
| `--reset-owner-password` | Print a new password. Stop Brine first. Give `--data-dir` and no other flag |
| `--reset-second-factor` | Remove the second factors. Stop Brine first. Give `--data-dir`, and `--audit-dir` if you use it |
| `--restore-drill FILE`, `--restore-drill-dir DIR` | [Check a snapshot of Brine](/backups/brine/) |
| `--version` | Version and Pkl |
| `--print-schema` | The address that new stacks `amends` |
| `--dev` | Serve pages from the source code |

`brine licenses` prints licences, and `brine healthcheck` asks a running Brine if it is
well. To work with stacks, use [`brinectl`](#brinectl).

## Agent

`brine agent` runs on a [paired host](/hosts/add/). The join command writes these for you.

| Flag | Default | Meaning |
|---|---|---|
| `--state-dir` | `/var/lib/brine-agent` | The agent's key and pairing |
| `--engine` | `docker` | `docker` or `podman` |
| `--engine-socket` | `/var/run/docker.sock` or `/run/podman/podman.sock` | Absolute path |
| `--deploy-dir` | `<state-dir>/deploy` | Deploy state, secret files and uploaded stack files |
| `--allow-console` | off | Let Brine open a shell in this host's containers |
| `--self-upgrade` | off | Let Brine upgrade the agent |
| `--keep-images` | `2` | As for the server |
| `--network-range` | `10.213.0.0/16` | As for the server |
| `--shutdown-wait` | `3m` | Wait for running deploys when stopped |
| `--pkl` | `DILL_PKL_PATH`, else the built-in one | Pkl program |

The agent reads its pairing code from `BRINE_JOIN`. In a container:

- Mount `--deploy-dir` at the same path inside and on the host.
- Set a stop timeout longer than `--shutdown-wait`, such as `--stop-timeout 200`. Else a running deploy ends as unknown.

## brinectl

Flags of [`brinectl`](/automation/command-line/) go before or after the arguments.

| Flag | Command | Meaning |
|---|---|---|
| `--json` | all | Print JSON |
| `--insecure-http` | all | Allow `http://` to another machine, which sends the token unencrypted |
| `-m "message"` | `deploy` | Commit every change in the folder first |
| `--yes` | `deploy`, `goback`, `run` | Do not ask. Needed without a terminal |
| `--to ID` | `goback` | The deploy to go back to: 8 or more characters from `history`. Default: the one before |
| `--no-rollback` | `update` | Leave a failed update as it is. Needed where the host cannot roll back |
| `--wait` | `apply`, `update`, `backup`, `job run` | Follow to the end. On, but off for `job run`. `--wait=false` returns once sent |
| `--stop-anyway SERVICES` | `deploy`, `apply`, `update`, `goback`, `restart`, `stop`, `backup` | Stop these services though they said not now, as `game,web`. Also goes ahead when a `beforeStop` job failed. Can repeat |
| `--timeout TIME` | `clone`, `diff`, `deploy`, `plan`, `apply`, `update`, `goback`, `restart`, `stop`, `start`, `backup`, `job run`, `run`, `answer` | How long to wait, `30m`. `2h` for `run` and `answer` |
| `--follow` | `logs` | Go on printing |
| `--tail N` | `logs` | Last lines of each container, `100` |
| `--all` | `updates` | Every stack, also in a stack's folder |

### Address and token

`brinectl login` saves both in `~/.config/brine/cli.json`, as `{"url": "…", "token": "…"}`. It must be readable by you only (`chmod 600`).

These variables replace the saved file. Set the address and a token together.

| Variable | Holds |
|---|---|
| `BRINE_URL` | Brine's address. `http://` works only for this machine |
| `BRINE_TOKEN_FILE` | A file with the token, for scripts |
| `BRINE_TOKEN` | The token itself. Do not set both token variables |

### What a token may run

The reading commands are `stacks`, `status`, `history`, `logs`, `attention`, `updates`, `jobs`, `job log`, `snapshots` and `routines`.

| Token | Runs |
|---|---|
| **Owner** | Everything |
| **Deployer** | All but `diff`. `deploy` cannot push changed files |
| [Limited](/access/tokens/#limited-tokens), may also deploy | All a deployer's but `goback` and `backup` |
| Limited, may also plan | Reading commands, `plan` and `clone` |
| **Viewer**, or limited, may read | Reading commands |

A limited token reaches only its stacks.

### Exit codes

| Code | Means |
|---|---|
| 0 | Done, also when there was nothing to update or deploy |
| 1 | Failed, or could not be read. `clone`: a stack could not be cloned or brought forward |
| 2 | Wrong use |
| 3 | Refused: nothing was deployed or started |
| 4 | Unknown: it may have been done. Run `brinectl status STACK` before you retry |
| 5 | `plan` and `diff`: nothing to change |
| 6 | `attention`: something needs attention |
