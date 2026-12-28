---
title: Command line
description: Plan, apply, update and read logs from a terminal or a CI job.
---

The `brine` program is also a client for a running Brine. Use it from your own
machine, cron or CI. Get it from the
[releases page](https://github.com/umayr/brine/releases), or
[run it from the image](#run-it-from-the-image).

## Give it a token

Make a [limited token](/access/tokens/#limited-tokens). Put it in a file that only
you can read, then set the address and the file:

```sh
export BRINE_URL=https://brine.example.com
export BRINE_TOKEN_FILE="$HOME/.brine-token"
```

`BRINE_TOKEN` can hold the token itself instead; do not set both. You can also
write `~/.config/brine/cli.json` and make it readable by you only (`chmod 600`):

```json title="~/.config/brine/cli.json"
{"url": "https://brine.example.com", "token": "…"}
```

If any of the variables is set, Brine ignores the file. `http://` works only for
this machine. `--insecure-http` allows it elsewhere, but the token then crosses
the network unencrypted.

## Commands

A stack is written as `host/name`, such as `nas/photos`; `local` is Brine's own
machine.

| Command | Does |
|---|---|
| `brine stacks` | List the stacks |
| `brine status STACK` | Containers and the last request |
| `brine plan STACK` | What a deploy would change, and the plan's ID |
| `brine apply STACK PLAN-ID` | Apply that plan |
| `brine update STACK` | Pull newer images and deploy them |
| `brine logs STACK [SERVICE]` | Logs; `--follow`, `--tail 100` |
| `brine restart STACK`, `stop`, `start` | Restart, stop or start |
| `brine runs`, `brine run ID` | List saved runs, or show one. Neither starts one |

`apply` takes only the stack's latest plan, and refuses it if files or variables
changed since. `update` puts the old containers back if it fails. Use
`--no-rollback` where the host cannot roll back.

`apply` and `update` wait for the end, up to 30 minutes (`--timeout`).
`--wait=false` returns once the request is sent. Add `--json` for scripts.

## Exit codes

| Code | Means |
|---|---|
| 0 | Done, also when there was nothing to update |
| 1 | Failed, or could not be read |
| 2 | Wrong use |
| 3 | Refused: nothing started |
| 4 | Unknown: it may have been done |
| 5 | `plan`: nothing to change |

Brine sends nothing twice. After a 4, run `brine status STACK` before you try
again.

## Run it from the image

The program is in Brine's image. To update a stack every night at four with cron,
with the token in `/etc/brine-token`:

```text
0 4 * * * docker run --rm --entrypoint brine -v /etc/brine-token:/token:ro -e BRINE_TOKEN_FILE=/token -e BRINE_URL=https://brine.example.com ghcr.io/umayr/brine:v%VERSION% update local/photos
```

In GitHub Actions, where the runner must be able to reach Brine:

```yaml
- name: Deploy
  env:
    BRINE_URL: https://brine.example.com
    BRINE_TOKEN: ${{ secrets.BRINE_TOKEN }}
  run: docker run --rm --entrypoint brine -e BRINE_URL -e BRINE_TOKEN ghcr.io/umayr/brine:v%VERSION% update local/photos
```
