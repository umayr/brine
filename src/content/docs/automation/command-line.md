---
title: Use the command line
description: Plan, apply, update and read logs from a terminal or a CI job.
---

Plan, apply, update and read logs from a terminal or CI.

## Connect to Brine

1. Get `brine` from the [releases page](https://github.com/umayr/brine/releases).
2. Make a [limited token](/access/tokens/#limited-tokens).
3. Put it in a file that only you can read.
4. Set the address and the file:

   ```sh
   export BRINE_URL=https://brine.example.com
   export BRINE_TOKEN_FILE="$HOME/.brine-token"
   ```

`http://` works only for this machine. `--insecure-http` allows it elsewhere, but sends the token unencrypted.

## Commands

A stack is `host/name`, such as `nas/photos`; `local` is Brine's own machine.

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

`apply` takes only the latest plan, and refuses it after files or variables change. A failed `update` puts the old containers back. Use `--no-rollback` where the host cannot roll back.

## Exit codes

| Code | Means |
|---|---|
| 0 | Done, also when there was nothing to update |
| 1 | Failed, or could not be read |
| 2 | Wrong use |
| 3 | Refused: nothing started |
| 4 | Unknown: it may have been done. Run `brine status STACK` before you retry |
| 5 | `plan`: nothing to change |

<details>
<summary>You want a config file, or other output and waiting</summary>

`BRINE_TOKEN` can hold the token itself; do not set both token variables. Or write this file and make it readable by you only (`chmod 600`):

```json title="~/.config/brine/cli.json"
{"url": "https://brine.example.com", "token": "…"}
```

If any of the variables is set, Brine ignores the file.

`apply` and `update` wait for the end, up to 30 minutes (`--timeout`). `--wait=false` returns once the request is sent. Add `--json` for scripts.

</details>

<details>
<summary>Run it from the image, in cron or GitHub Actions</summary>

The program is in Brine's image. To update a stack every night at four with cron, with the token in `/etc/brine-token`:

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

</details>
