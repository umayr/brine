# Command line

The `brine` binary is also a client: with a command as its first argument it asks a
running Brine over its [API](api.md). With flags only, it is the server.

| Command | Does |
|---|---|
| `brine stacks` | List the stacks |
| `brine status STACK` | Its containers and last request |
| `brine plan STACK` | Print what a deploy would change, and the plan's ID |
| `brine apply STACK PLAN-ID` | Apply that plan |
| `brine update STACK` | Pull newer images and deploy them |
| `brine logs STACK [SERVICE]` | Print logs; `--follow`, `--tail 100` |
| `brine restart STACK`, `stop`, `start` | |
| `brine runs`, `brine run ID` | List [runs](runs.md); show one and how it last went. Neither starts one |

`STACK` is `host/name`, as `brine stacks` lists it; `local` is Brine's own host.

`apply` takes only the stack's latest plan, and refuses it when the files or variables it
was made from changed. No command plans and applies without the ID, but `update` applies
what it pulled. It puts the previous containers back if it fails; `--no-rollback` leaves
that out, and is needed where the host cannot do it.

## Address and token

Make a [limited token](security.md#limited-tokens) under **Settings → API tokens**. Then
set `BRINE_URL` and `BRINE_TOKEN_FILE` (or `BRINE_TOKEN`), or write
`~/.config/brine/cli.json`, which is refused when others can read it:

```json
{"url": "https://brine.example.com", "token": "…"}
```

If any of the variables is set, the file is not read. There is no flag for a token.
`http://` works only for this machine, or with `--insecure-http`. Redirects are not
followed.

## Waiting, and exit codes

`apply` and `update` follow the request to its end, for up to `--timeout 30m`.
`--wait=false` returns once it is sent. They read its state after a second, then less
often, down to every 5 seconds, or every 30 while Brine does not answer.

| Code | Means |
|---|---|
| 0 | Done, also when there was nothing to update |
| 1 | Failed, or could not be read |
| 2 | Wrong use |
| 3 | Refused: nothing was started |
| 4 | Unknown: the connection or the time ran out, or the host did not say. It may have been done |
| 5 | `plan`: nothing to change |

Nothing is sent twice. After a 4, look with `brine status STACK` before you try again.

## JSON

`--json` prints one document. `logs` prints one `{"container","line"}` on each line.

| Command | Fields |
|---|---|
| `stacks` | `stacks`: `name`, `source` (`workspace`, `git`), `host` (`local` for Brine's own), `unreadable` |
| `status` | `stack`, `containers` (`name`, `service`, `image`, `state`, `status`, `health_status`; `null` when unreadable, with `error`), `last_request` (`id`, `action`, `actor`, `state`, `outcome`, `reason`, `sent_at`, or `null`) |
| `plan` | `stack`, `request_id`, `up_to_date`, `rollback`, `changes` (`action`, `kind`, `name`, `service`, `fields`: `name`, `before`, `after`, `redacted`), `jobs`, `snapshots`, `checks` |
| `apply`, `update`, `restart`, `stop`, `start` | `stack`, `action`, `request_id`, `outcome` (`success`, `up_to_date`, `sent`, `failure`, `unknown`), `reason`, `note`, `jobs`, `snapshots`, `checks`, `output` |
| `runs`, `run` | `runs`, or one: `id`, `name`, `action`, `stacks`, `schedule`, `last` (`id`, `state`, `reason`, `scheduled`, `at`, `ended`, `steps`: `stack`, `state`, `reason`, `request_id`) |
| Any that did not work | `action`, `stack`, `request_id`, `error`, and `outcome`: also `refused` or `wrong_use` |

Empty fields may be absent.

## Examples

The binary is in Brine's image. With cron, every night at four:

```text
0 4 * * * docker run --rm --entrypoint brine -v /etc/brine-token:/token:ro -e BRINE_TOKEN_FILE=/token -e BRINE_URL=https://brine.example.com ghcr.io/umayr/brine:VERSION update blog
```

In GitHub Actions, after a step that pushed the stack's image:

```yaml
- name: Deploy
  env:
    BRINE_URL: https://brine.example.com
    BRINE_TOKEN: ${{ secrets.BRINE_TOKEN }}
  run: docker run --rm --entrypoint brine -e BRINE_URL -e BRINE_TOKEN ghcr.io/umayr/brine:VERSION update blog
```

VERSION is the first release that has the command line, or a later one.
