# Testing and conformance

For contributors. Run `make` from the repository root; other paths are relative to `dill/`.

## Tests

```sh
make dill test vet validate PKL=/path/to/pkl   # build, unit tests, schema and examples
make integration-test-offline                  # CLI and fixtures, no engine
DILL_TEST_ENGINE=docker DOCKER_HOST=unix:///var/run/docker.sock make integration-test
DILL_TEST_ENGINE=podman PODMAN_SOCKET=unix:///tmp/podman.sock make integration-test
DILL_TEST_ENGINE=docker make realstack-test    # whole stacks; DILL_REALSTACK=full for all
```

`python3 scripts/install-pkl.py /path/to/pkl` installs the pinned Pkl. **Engine tests create and remove containers, networks, volumes and images: use a disposable engine.** An offline run proves nothing about either adapter.

| Variable | Meaning |
|---|---|
| `DILL_BINARY` | Test an existing build (absolute path) |
| `DILL_TEST_FEATURE` | The tests of one feature, such as `networks` |
| `DILL_TEST_RUN` | `-run` filter through `make` |
| `DILL_TEST_TIMEOUT` | Command timeout in fixtures |
| `DILL_TEST_SUITE_TIMEOUT` | Whole suite, default 75m |
| `DILL_TEST_KEEP=1` | Keep failed stacks |
| `DILL_TEST_CGROUP_CPU=1` | CPU quota check; needs cgroup v2 and a private cgroup namespace |
| `DILL_REALSTACK_ENGINE_RESTART` | Command restarting the disposable engine (full real stacks) |

On macOS, `scripts/integration-colima-docker.sh`, `integration-lima-podman.sh` and `integration-local.sh` create VM engines. CI runs Docker and Podman 4.9; behavior needing Podman 5 has unit tests only.

## What conformance tests promise

`TestConformancePreflightFailuresMutateNothing` injects one fault into a pending change and requires the same engine inventory afterwards. It covers: evaluation and schema errors, dependency and label errors, foreign containers, volumes and networks, missing external resources, unmet job requirements, missing image health check or prepared image, unauthorized privilege, and Podman-unsupported properties. Unit tests with a fake engine (`TestConformanceUpFailureBeforeMutation` and others) cover the same ordering.

- Job and image checks run after `pullPolicy = "always"` pulls, so pulled images can remain.
- [Probes](https://umayr.github.io/brine/dill/failures/#before-anything-stops) cover create-time failures, not start failures.
- Skips are logged with a reason and are not passes: Podman-only cases on Docker, `cpuset` on rootless Podman CI, and unsupported Podman properties.

Not covered: operator policy, permission, size and mount-identity checks, and checks before each individual disruptive action.

## Code map

| Debugging | Start at |
|---|---|
| A value differs from the Pkl | [`config/loader.go`](../internal/config/loader.go), then [`normalize.go`](../internal/config/normalize.go) |
| Unexpected create, recreate or remove | [`plan/plan.go`](../internal/plan/plan.go), [`ports.go`](../internal/plan/ports.go) |
| Planned right, acted wrong | [`cmd/dill/up.go`](../cmd/dill/up.go), [`core/deploy.go`](../internal/core/deploy.go), [`dag/dag.go`](../internal/dag/dag.go) |
| One engine only | [`orchestrator`](../internal/orchestrator/orchestrator.go): compare how [Docker](../internal/orchestrator/docker.go) and [Podman](../internal/orchestrator/podman.go) both create and inspect the setting |
| Reviewed deploys (Brine) | [`host` package docs](../host/doc.go); plain `core.Deploy` has none of its guarantees |

`dill/host` is the only public Go package (`github.com/umayr/brine/dill/host`).
