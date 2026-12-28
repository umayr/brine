---
title: Use dill in scripts
description: JSON output, exit codes and errors of dill, for your own scripts.
---

Read `dill` from a script by its exit code and JSON output.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success, also `diff` with differences |
| 1 | Failure, `plan` found changes, or `doctor` found problems |
| 2 | Wrong use or invalid recipe |
| 3 | `cutover` found things to do |
| 130 | `logs` was interrupted |

A command run in a container exits with 1, whatever it returned. `rm` and `teardown` exit with 0 when you answer no.

## JSON

Add `--format json`. `config`, `caps` and `catalog` print JSON without it.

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
| `plan`, `diff` | See [Plan](#plan) |
| `cutover` | `ready`, `stack`, and `items` with `kind`, `resource`, `status`, `detail`, `action` |
| `catalog` | Version `dill.catalog/1` |
| `secrets` | Contract `dill.secrets/1` |

Only `catalog`, `secrets` and `validate --format operation-v1` have a version; other shapes can change. Commands that change things have no JSON. In `ps`, a failed lookup is `state: "error"`.

## Plan

```json
{
  "changes": [{"service": "db", "kind": "recreate",
    "diffs": [{"field": "image", "before": "example/db:1", "after": "example/db:2"}]}],
  "summary": {"create": 0, "recreate": 1, "remove": 0, "noop": 0},
  "orphans": ["notes_old"]
}
```

`kind` is `create`, `recreate`, `restart`, `remove` or `noop`. `orphans` are containers that `up` keeps; they do not change the exit code.

## Errors

`validate`, `plan`, `diff`, `cutover` and `version` print `{"error": …, "kind": …}` on failure.

| `kind` | Exit | Meaning |
|---|---|---|
| `invalid_input` | 2 | The recipe was read but is not allowed |
| `evaluator_failure` | 1 | Pkl could not read it: syntax, type or missing variable. `diagnostics` may give `file`, `line`, `message` |
| `operational_failure` | 1 | Anything else |

The error text can hold values from the recipe, so keep it private.

## Catalog

`dill catalog` lists what each service exposes, for proxies and monitors.

:::caution
Anything in an image name, hostname, alias or `catalog.` label is published. Put no secrets there.
:::
