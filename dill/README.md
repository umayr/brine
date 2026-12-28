# Dill

Dill deploys container stacks to Docker or Podman from a typed [Pkl](https://pkl-lang.org) file. It catches mistakes before touching the engine, shows a plan, and changes only containers it created, unless you tell it to [take over](https://umayr.github.io/brine/dill/from-compose/) others. It is a CLI and needs no server; [Brine](../README.md) is its optional web UI, released with the same version.

## Install

Download `dill-<os>-<arch>` and `SHA256SUMS` from a [release](https://github.com/umayr/brine/releases) and verify before running:

```sh
asset=dill-linux-amd64
entry=$(grep -Ex "[0-9a-f]{64}  ${asset}" SHA256SUMS) &&
  printf '%s\n' "$entry" | sha256sum -c -     # macOS: shasum -a 256 -c -
chmod +x $asset && mv $asset ~/.local/bin/dill
```

The checksum is not a signature and does not cover Pkl. Or build from the repository root: `make dill` puts `dill` and the Compose and Quadlet importer `dill-import` in `bin/`.

A released `dill` holds the Pkl it needs ([licences](internal/loader/licenses/), also `dill licenses`); `DILL_PKL_PATH` names another. One built from source uses `pkl` on `PATH`, else downloads its pinned version and verifies it. Run `dill doctor` to check Pkl and the engine.

## First stack

`compose.pkl`:

```pkl
amends "dill:schema@0.45.0"

name = "web"
engine = "docker"   // or podman; default: the one that answers
services {
  ["web"] {
    image = "nginx:alpine"
    ports { ["web"] { target = 80; published = 8080 } }
  }
}
```

```sh
dill validate   # no engine needed
dill plan       # what would change; exit 1 if anything would
dill up
dill ps
dill down       # keeps volumes and networks
```

More in [`examples/`](examples). Evaluating a recipe runs Pkl, which reads environment variables and files: use only recipes you trust.

Dill refuses a container that has the wanted name but not this stack's and service's labels, even with `--force-recreate`. Rename or remove it yourself, or [take it over](https://umayr.github.io/brine/dill/from-compose/).

## Commands

| Command | Does |
|---|---|
| `up`, `plan`, `diff` | Create or update; preview |
| `stop`, `start`, `restart` | Keep the containers |
| `down`, `rm` | Remove containers |
| `teardown` | Also remove images and networks; `--delete-volumes` **deletes data** |
| `logs`, `exec`, `ps`, `status`, `stacks` | Inspect |
| `job`, `lock`, `secrets`, `cutover`, `recover` | Jobs, image pins, secret files, Compose moves, rollback recovery |

All commands, flags and exit codes: [commands](https://umayr.github.io/brine/dill/commands/). `dill up` keeps containers of services you removed from the recipe unless you pass `--prune`.

## Documentation

- [Use Dill without Brine](https://umayr.github.io/brine/dill/start/)
- [Commands](https://umayr.github.io/brine/dill/commands/) and [every recipe field](https://umayr.github.io/brine/recipes/fields/)
- [Keep data](https://umayr.github.io/brine/recipes/data/): volumes, storage markers, snapshots
- [From Compose](https://umayr.github.io/brine/dill/from-compose/) and [from Quadlet](https://umayr.github.io/brine/dill/from-quadlet/)
- [When a deploy fails](https://umayr.github.io/brine/dill/failures/)

For contributors: [testing and conformance](docs/conformance.md),
[config hash policy](docs/config-hash-policy.md), [schema release](docs/schema-release.md).

## Testing

Run `make dill test vet validate` from the repository root. Engine tests need a disposable engine: see [testing and conformance](docs/conformance.md).
