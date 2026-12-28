---
title: Use dill in scripts
description: JSON output, exit codes and errors of dill, for your own scripts.
---

Read `dill` from a script: by its exit code and its JSON output.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success, also `diff` with differences |
| 1 | Failure, `plan` found changes, or `doctor` found problems |
| 2 | Wrong use or invalid recipe |
| 3 | `cutover` found things to do |
| 130 | `logs` was interrupted |

A command that runs in a container exits with 1, whatever the program returned. `rm` and
`teardown` exit with 0 when you answer no.

## JSON

Add `--format json`. `config`, `caps` and `catalog` print JSON by default. Keep stderr
apart, and do not read progress text.

| Command | Output |
|---|---|
| `version` | `{"version":"…"}` |
| `config` | The recipe, with environment values as `[redacted]` |
| `ps` | List of `name`, `id`, `state`, `status`, `image`, `ports` |
| `status` | `stack`, `engine`, `config_file`, `services`, `containers` |
| `stacks` | List of `name`, `engine`, `containers`, `running`, `stopped` |
| `images`, `volumes`, `port` | Lists; `port` can be `null` |
| `doctor` | List of `name`, `ok`, `detail` |
| `validate` | `{"valid":true}`, or `valid`, `error`, `kind` |
| `plan`, `diff` | See below |
| `cutover` | `ready`, `stack`, and `items` with `kind`, `resource`, `status`, `detail`, `action` |
| `catalog` | Version `dill.catalog/1` |
| `secrets` | Contract `dill.secrets/1` |

Only `catalog`, `secrets` and `validate --format operation-v1` have a version. The other
shapes can change in a later release. `up`, `down`, `stop`, `start`, `restart`, `pull`,
`wait`, `logs`, `exec`, `top`, `cp`, `rm` and `teardown` have no JSON.

In `ps`, a failed lookup is `state: "error"`, and the command may still succeed.

## Plan

```json
{
  "changes": [{"service": "db", "kind": "recreate",
    "diffs": [{"field": "image", "before": "example/db:1", "after": "example/db:2"}]}],
  "summary": {"create": 0, "recreate": 1, "remove": 0, "noop": 0},
  "orphans": ["notes_old"]
}
```

`kind` is `create`, `recreate`, `restart`, `remove` or `noop`. There can also be `engine`,
`volumes`, `networks`, `hooks` and `snapshots`, and a change can have `keptVolumes`. Environment values are
never shown. `orphans` are containers that `up` keeps; they do not change the exit code.

## Errors

With `--format json`, `validate`, `plan`, `diff`, `cutover` and `version` print
`{"error": …, "kind": …}` when they fail. Other commands write to stderr.

| `kind` | Exit | Meaning |
|---|---|---|
| `invalid_input` | 2 | The recipe was read but is not allowed |
| `evaluator_failure` | 1 | Pkl could not read it: syntax, type or missing variable. `diagnostics` may give `file`, `line`, `message` |
| `operational_failure` | 1 | Anything else |

Do not retry an unchanged recipe after `evaluator_failure`. The error text can hold
values from the recipe, so treat it as private.

## Catalog

`dill catalog` lists each service's image, hostname, networks, opened ports, health check
kind and the labels that start with `catalog.`. It needs no engine.

Anything in an image name, hostname, alias or `catalog.` label is published, so put no
secrets there. Check `version` and ignore fields you do not know.
