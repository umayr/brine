# Machine output

For scripts. Apart from `dill.catalog/1`, `dill.validate/1` and `dill.secrets/1`, the JSON is unversioned and may change. Keep stderr out of stdout before parsing. Do not parse human progress text.

## JSON output

Select `--format json` (default `text`; `config`, `caps` and `catalog` default to JSON).

| Command | stdout |
|---|---|
| `version` | `{"version":"…"}` |
| `caps` | adapter limits object |
| `config` | resolved recipe (`engine` only if it names one), also `--format yaml`; JSON has no trailing newline. Env values are `[redacted]` unless `--show-env`; other fields may be sensitive |
| `images` | `[{service,image}]`, sorted |
| `volumes` | `["name"]` |
| `ps` | `[{name,id,state,status,image,ports}]`; a failed lookup is `state:"error"` with the message in `status`, not necessarily a failing exit; `ports` may be null |
| `status` | `{stack,engine,config_file,services,containers}` |
| `stacks`, `ls` | `[{name,engine,containers,running,stopped}]` |
| `port` | `["…"]` or `null` |
| `doctor` | `[{name,ok,detail?}]`; exit 1 if any check fails |
| `validate` | `{"valid":true}` or `{"valid":false,error,kind,diagnostics?}` |
| `plan`, `diff` | see below |
| `cutover` | [report](move-from-compose.md#4-check) |
| `catalog` | [catalog](catalog.md) |
| `secrets …` | [secrets](secrets.md#commands) |
| `coordination …` | `{version,record,error}` |

`up`, `down`, `stop`, `start`, `restart`, `pull`, `wait`, `logs`, `exec`, `top`, `cp`, `rm` and `teardown` have no JSON. `rm` and `teardown` exit 0 when you decline the prompt.

### `plan` and `diff`

```json
{
  "changes": [{"service": "db", "kind": "recreate",
    "diffs": [{"field": "image", "before": "example/db:1", "after": "example/db:2"}]}],
  "summary": {"create": 0, "recreate": 1, "remove": 0, "noop": 0},
  "orphans": ["app_legacy"]
}
```

- `kind`: `create`, `recreate`, `restart`, `remove`, `noop`. `diffs` may be null or empty. `summary` has `restart` only when nonzero.
- Optional, at the top level: `engine` (the one that was taken, when the recipe names none), `volumes` and `networks` (`{name,action}`), `hooks` (`{phase,job,services,manual?}`), `snapshots` (services with a snapshot block that would be replaced on another image), `orphans` (`plan` only: containers `up` keeps; not in `changes`, `summary` or the exit status. `diff` lists them as `remove`).
- Optional, in a change: `keptVolumes` (`{name,target}`, the anonymous volumes a recreated container keeps).
- Env diffs never carry values: `[redacted]`, or `[unset]` for a key missing live.
- `plan` exits 1 if anything would change; `diff` exits 0.

## Errors

[Exit codes](commands.md#exit-codes). On failure:

- `validate`, `plan`, `diff`, `cutover` and `version` print `{"error","kind"}` (validate adds `valid`) once the command has parsed `--format json`. An earlier failure (global flag, env file) does not.
- Other commands print errors to stderr and usually nothing to stdout. A failed `catalog` prints nothing: keep your previous data.
- A child engine command's exit status becomes 1.
- Output can be partial if writing fails.

`up`, `plan`, `diff`, `start`, `restart`, `pull`, `teardown`, `job` and `down`/`stop`/`rm` without `-p` validate the whole recipe before opening an engine. With `-p`, those three fall back to container labels. One exception to exit 2: `up` rejecting an [engine limit](capabilities.md) exits 1, and `validate` does not check it.

## Classifying evaluation failures

`kind` is:

| `kind` | Exit | Meaning |
|---|---|---|
| `invalid_input` | 2 | Pkl evaluated; Dill rejected the result, or usage error |
| `evaluator_failure` | 1 | Pkl could not evaluate: type or constraint failure, syntax, missing import or variable, refused module. Usually the author's mistake |
| `operational_failure` | 1 | Anything else |

Pkl reports all evaluator causes as text, so Dill cannot split them. Show the author `error` (it can be sensitive), do not report an engine failure, and do not retry an unchanged recipe automatically.

`diagnostics` (only on `evaluator_failure`, best effort, may be absent):

```json
{"diagnostics": [{"file": "mod.pkl", "line": 1, "message": "Operator `+` is not defined …"}]}
```

- `file` is relative to the recipe's folder; files outside it, `package://` modules and absolute paths are never emitted.
- `line` is 1-based and may be the use site rather than the cause. No column.
- `message` is Pkl's first line, at most 300 bytes. Up to 32 entries, innermost first.

## `validate --format operation-v1`

One object: `version` (`dill.validate/1`), `operation` (`validate`), `outcome` (`succeeded`, `invalid_input`, `failed`, `cancelled`), `engineEffects` (`none`), `stack` (on success). It carries no error text; Pkl type errors are `failed`. A missing object is not success. It validates offline only: no engine check.

## Golden fixtures

[`testdata/golden/manifest.json`](../testdata/golden/manifest.json) lists exact CLI output for `plan`, `validate` and `ps`. Tests compare against it; `UPDATE_GOLDEN=1 make test` rewrites it.
