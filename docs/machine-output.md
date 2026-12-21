# Machine-readable CLI output

This inventories the built-in `dill` CLI in this checkout, not a promise that
all output is a stable API. External `dill-<command>` plugins, including any
separately installed executables, define their own behavior. Discovery is
per-surface: do not infer support from the binary version, a different command,
or a future proposal. Command flags below follow the command name; global
flags generally precede it. Go flag parsing stops at the first positional
operand, so put command options before service names.

## Golden fixtures

[`testdata/golden/manifest.json`](../testdata/golden/manifest.json) lists every
golden set with its contract and directory, including the `dill.preflight/1` and
`dill.operation/1` sets that stay beside their packages. Consumers vendor these
files from a release tag; all data is synthetic.

Each file under `testdata/golden/` is the exact bytes a Dill encoder wrote in a
test: CLI stdout, or an HTTP response body. A test fails when an encoder's output
changes or a file is no longer produced. `UPDATE_GOLDEN=1 make test` rewrites
them. A `-NNN` suffix is the HTTP status of that response. Clock and random
values are replaced with fixed ones after encoding, so signatures and digests
that cover them (prepared candidate, snapshot stage) do not verify.

| Set | What it holds |
| --- | --- |
| `cli` | `plan`, `validate` and `ps` with `--format json` |
| `agent-capabilities` | `dill.agent.capabilities.v1` |
| `agent-deploy` | agent journal identity and deployment status, including failed applies with `errors` |
| `agent-read` | session, inventory, inspect, logs (NDJSON), reveal, container memory and metrics, errors |
| `prepared-update` | `dill.prepared-update/1` review |
| `broker` | broker secrets journal, requirements, prepare, review, apply, status, retirement, inputs, local adapter |
| `serve` | `dill serve` health, status, snapshot staging and manifest, errors |

Not covered:

* Agent HTTPS rejections are plain text with a status code, not a JSON contract.
* The `heartbeat` log event and the `duration` and `byte_limit` log endings need
  a long or 1 MiB stream.
* The values in `agent-read` come from synthetic backends, and the broker review
  preview is the frozen preflight fixture. They fix the encoding, not what an
  engine reports.

Brine's `scripts/refresh-dill-goldens.sh` needs one more directory besides
`internal/preflight/testdata` and `internal/operation/testdata`:
`testdata/golden`, copied with its subdirectories (`git ls-tree -r`).

## Finite legacy JSON

Unless stated otherwise, select `--format json`; the default is text. A
successful encoding is one JSON value on stdout, normally newline terminated.
These are existing unversioned representations, not a common envelope.

| Built-in | Successful stdout JSON | Important details |
| --- | --- | --- |
| `version` | `{"version":"..."}` | Default is text. Selected-JSON usage errors produce `{error,kind}`. |
| `caps` | adapter capability object | JSON is the default; `--format json` is also accepted. `--engine` selects static Docker/Podman capabilities, not target readiness; see [capabilities](capabilities.md). |
| `config` | resolved configuration object | JSON is the default, `--format yaml` is also supported. JSON is indented and **has no appended newline**. Every env value is `[redacted]` (empty stays empty) in both formats unless `--show-env` is given. Other fields can contain sensitive configuration; protect stdout. |
| `images` | array of `{service,image}` | Sorted by service; empty array is `[]`. Desired configuration, not an image inventory. |
| `volumes` | array of volume name strings | Stack-owned volumes; empty array is `[]`. |
| `ps` | array of `{name,id,state,status,image,ports}` | Empty array is `[]`; `--all` appends missing configured services in service name order. A per-container lookup failure is represented by `state: "error"` and its message in `status`, not necessarily a failing exit. `ports` can be null. |
| `status` | `{stack,engine,config_file,services,containers}` | Container elements have the `ps` fields; see implementation for empty/null behavior. |
| `stacks`, `ls` | array of `{name,engine,containers,running,stopped}` | `ls` aliases `stacks`; empty array is `[]`. |
| `port` | array of published-port strings, or `null` | Optional container-port operand filters with string matching, not a structured port parser. |
| `doctor` | array of `{name,ok,detail?}` | Detail may contain paths or diagnostics. Exit 1 if any check fails, even though JSON was successfully rendered. |
| `validate` | `{"valid":true}` or `{valid:false,error,kind[,diagnostics]}` | `kind` is `invalid_input`, `evaluator_failure`, or `operational_failure`; error text can be sensitive. `--stdin` reads Pkl via a temporary file. |
| `plan`, `diff` | `{changes,summary}` | `changes` is an array of `{service,kind,diffs}`; kind is `create`, `recreate`, `remove`, or `noop`; a `recreate` entry lists in `keptVolumes`, when there are any, the anonymous volumes its new container mounts again (each `{name,target}`); diffs may be null or an array of `{field,before,after}`. Summary has numeric `create`, `recreate`, `remove`, `noop`. `plan` without `--prune` lists in `orphans`, when there are any, the container names of omitted services that `up` keeps; they are not in `changes`, the summary or the exit status. Env diffs (`env.NAME`) never carry values: before/after are `[redacted]` (or `[unset]` for a key missing live), so only the key and change kind show; other fields can contain sensitive configuration. Selected-JSON failures use `{error,kind[,diagnostics]}` as for validate. `plan` exits 1 for drift; `diff` exits 0 for drift. |

Legacy success JSON does **not** imply JSON errors. For `caps`, `config`,
`images`, `volumes`, `ps`, `status`, `stacks`/`ls`, `port`, and `doctor`,
errors generally leave stdout empty and print diagnostics to stderr. Even
`plan`, `diff`, `validate`, and `version` only produce their failure object
once their local parser has actually selected JSON: a global parse/env-file
failure, or a local parse failure before `--format json`, can happen first.
Flag parser diagnostics and the normal top-level error may both appear on
stderr, including alongside a JSON failure. Output delivery failures can leave
partial output; do not assume a parseable terminal document. Secret-enabled
invocations have special fixed diagnostics; do not treat legacy JSON as a
general secret-safe transport.

Normally exit 0 means success, 2 means usage or decoded invalid input, and 1
means operational/evaluator failure. Drift (`plan`) and failed checks
(`doctor`) are the important result-with-exit-1 exceptions. Nonzero is not a
reliable distinction between drift and failure without checking the result.
A child engine command's exit status is not passed through verbatim by these
legacy wrappers: a child error is generally exit 1.

### Exit and output across modes

* A usage error exits 2: an unknown command, flag, format, service, job or
  `--engine` value, or an unexpected argument. Where JSON failures are supported,
  `kind` is `invalid_input`.
* A configuration or usage failure prints nothing to stdout in text or YAML mode.
  `config` and `images` print nothing in JSON mode either.
* Only `validate` reads a configuration from stdin (`--stdin`). It reports the
  same exit code and JSON shape as for a file.
* `up`, `start`, `restart`, `pull`, `teardown`, `job`, `plan` and `diff` check
  the whole configuration before opening an engine, including services that were
  not selected. So do `down`, `stop` and `rm` without `-p`. With `-p`, those
  three fall back to container labels when the configuration cannot be loaded.
* `-f -` is a usage error (exit 2): `-f` always names a file, and only
  `validate --stdin` reads a configuration from stdin.
* `lock` honors the global `-f`; `lock --file` remains an alias. Naming two
  different files with both is a usage error.
* `diagnostics` classifies a configuration failure like `validate`: exit 2 when
  Dill rejects the configuration, exit 1 when Pkl evaluation fails. Its message
  stays fixed (`diagnostics configuration unavailable`).
* One exception exits 1 rather than 2: `up` rejects a setting that the selected
  engine adapter does not support (see [capabilities](capabilities.md)) before
  opening it. `validate` does not run that check.
* Two services publishing the same host port and protocol on overlapping
  addresses is invalid input, reported by every command that loads the
  configuration. An unset, `0.0.0.0` or `::` address overlaps every address;
  two different specific addresses do not. A published port of `0` (dynamic)
  never conflicts.

## Classifying evaluation failures

Exit 2 and `invalid_input` mean the configuration evaluated and Dill rejected it.
Exit 1 with `evaluator_failure` means Pkl could not evaluate it, which is often
still the author's mistake: a type or constraint failure in `dill.pkl`, a syntax
error, a missing import or property, or a refused module or resource.

Dill cannot split these. Pkl exits 1 for all of them and reports each as a text
message only, both on the command line and through its server API. Dill does not
classify that text, but it does read source locations from it (below).

### Diagnostics

`validate`, `plan`, `diff` and `cutover` with `--format json` may add an optional
`diagnostics` array to an `evaluator_failure` object, beside the unchanged
`error` and `kind`:

```json
{"valid":false,"error":"...","kind":"evaluator_failure",
 "diagnostics":[{"file":"mod.pkl","line":1,"message":"Operator `+` is not defined for operand types `Int` and `String`."}]}
```

- `file`: path relative to the directory of the configuration file, with `/`
  separators. Only files inside that directory are reported. Absolute paths,
  `package://` modules, the Pkl standard library, home directories and files
  outside the directory are never emitted. For `validate --stdin` the configured
  `-f` name replaces the private temporary file.
- `line`: 1-based. `column` is reserved and not emitted: Pkl trims the excerpt
  indentation, so its caret offset is not a source column.
- `message`: the first line of Pkl's message, at most 300 bytes. Entries for
  files reached through another file carry `referenced from here: ` before it.
  If that line would still expose a `file:` or `package:` URI, the home
  directory or any absolute path after project paths are made relative, no
  diagnostics are emitted at all.
- Entries run innermost project frame first (frames outside the project, such
  as the dill package or the Pkl standard library, are skipped), then the
  project files that led to it, at most 32.
- The parser targets the pinned Pkl report layout. Text that does not match it
  gives no `diagnostics` field. Dill's own post-evaluation validation
  (`invalid_input`) carries none.

Absence is not success and does not mean the failure has no location; presence
is best effort. A line can be the use site rather than the cause. Treat entries
as editor hints and always show `error`. `--format operation-v1` is unchanged
and carries no evaluator text or diagnostics.

Callers such as Brine and scripts should:

- Branch on `kind` from `validate`, `plan` or `diff` with `--format json`.
- Treat `evaluator_failure` as a configuration that needs attention. Show its
  author the `error` text (and `diagnostics`, when present, as hints), which can be sensitive, and do not report an engine or
  Dill failure.
- Not retry unchanged configuration automatically. A failed remote import can be
  transient, but cannot be told apart from the other causes.
- Not read `failed` from `validate --format operation-v1` as ruling out bad
  input. That format has no `kind`; run `validate --format json` for it.

## Explicitly versioned or specialized surfaces

* `catalog [--format json]`: one `dill.catalog/1` object per stack, derived from
  the evaluated configuration without opening an engine. JSON is the only
  format. A failure prints nothing to stdout; exit 2 is invalid input or usage,
  exit 1 an evaluator or operational failure. See [service catalog](catalog.md).
* `validate --format operation-v1`: one `dill.validate/1` object after argument
  parsing and stdin setup, with `version`, `operation`, `outcome`,
  `engineEffects`, and `stack`; errors still go to stderr and earlier failures
  may produce no object. It is offline validation, not a deployment guarantee.
  See [validation result](validation-operation-v1.md).
* `operation-capabilities [--format json]`: static JSON discovery, default
  JSON; invalid arguments exit 2 without a JSON result. `operation <action>
  --contract dill.operation/1 --format json ...` returns a bounded, redacted
  terminal result with independent outcome/effects, not a stream. It can prompt
  on stderr for attended destructive actions. Its `plan`/`diff` drift exit
  distinction persists. Missing/incomplete output means unknown, not success.
  See [operation contract](operation-v1.md) for selectors, supported actions,
  error codes, safety, and qualification boundaries.
* `preflight-capabilities [--format json]` provides static versioned discovery;
  `preflight <action> --contract dill.preflight/1 --format json ...` produces
  a bounded review for a restricted qualified host. It is not a reservation
  or authorization and may write coordination metadata. See
  [named preflight](named-preflight-v1.md). Unsupported discovery arguments
  can exit 2 without a result.
* `coordination inspect` and `coordination acknowledge` produce one JSON object
  `{version,record,error}` on stdout, including fixed-message argument and
  operational failures (exits 2 and 1 respectively); success exits 0. They
  inspect or acknowledge offline state, not replay or repair it. Acknowledge
  changes local metadata and requires explicit inspection attestation. See
  [coordination design](local-mutation-coordination-design.md).
* Strict-secret operation was removed. `secret-capabilities`, `secrets check`
  and the secret selector and proof flags are ordinary unknown commands and
  flags. See [retired entrypoints](retired-secret-entrypoints.md).
* `protocol` and `protocol run` are a separate experimental bounded transport,
  not an execution API. `protocol` emits one newline-terminated discovery JSON
  record; `protocol run` reads one bounded JSON request through EOF and emits
  NDJSON records. Discovery/check advertise only `protocol.check`; see the
  [protocol proposal](design/protocol-contract-19-proposal.md) and its fixtures.

## Non-JSON, interactive and streaming commands

| Built-in | Current behavior |
| --- | --- |
| `up` (also the default with no command), `down`, `stop`, `start`, `restart`, `pull`, `wait` | Human progress, typically stdout; `--quiet` suppresses applicable progress, not a JSON mode. `--dry-run` emits human descriptions where supported. `down` does not prompt. |
| `rm`, `teardown` | Human progress/stdout and destructive confirmation on stderr with input from stdin; `--yes` skips confirmation, `--dry-run` avoids it. Declining normally exits 0, not a machine success assertion. |
| `logs` | Raw container log bytes on stdout; `--follow` can run indefinitely. One container is unprefixed; multiple containers are streamed concurrently with line prefixes unless `--no-prefix`; TTY prefixes may be colored. Individual multi-container errors are warnings and do not necessarily cause a nonzero exit. No JSON/NDJSON log event format. |
| `exec` | Inherits stdin/stdout/stderr from the container process via engine CLI; interactive TTY when stdin is a terminal. No JSON wrapper. |
| `top`, `cp` | Delegate to the engine CLI; stdout/stderr are engine-defined; `cp` copies raw files, not JSON. |
| `fmt` | In-place formatting, or `--stdin` reads raw Pkl and writes formatted raw Pkl to stdout; Pkl diagnostics go to stderr. |
| `init` | Creates a starter Pkl file and prints a human confirmation, or a dry-run description. |

Pulls and `up` use terminal-dependent progress: non-TTY output reports the
start and discards incremental pull progress, whereas TTY output may use cursor
control and may suppress concurrent updates. Neither is an event protocol.
Help/unknown-command and flag diagnostics are human text on stderr; no-command
means `up`, not discovery. Pkl/evaluator, logging verbosity, engine subprocesses,
and failures can add diagnostics. Do not merge stderr into stdout before parsing
JSON; do not parse human progress as a stable interface.

## Gaps / future work, not implemented contracts

There is no universal versioned envelope for legacy commands, no structured
JSON logs/progress or replayable event stream, no generic machine interface for
`exec`, `top`, `cp`, or raw Pkl output, and no blanket redaction guarantee for
legacy JSON. Cross-command structured errors, reliable output delivery,
stream framing/backpressure, explicit capability negotiation for each format,
and security review are future design work, not current features. Prefer the
specific versioned discovery and contracts above when their scope fits; never
silently fall back from a required machine contract to human output.
