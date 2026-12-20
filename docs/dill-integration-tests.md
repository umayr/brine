# Released Dill integration tests

Brine links Dill v0.28.0 as a library: Brine's own agent and the agent on paired
hosts run its `host` package. Two opt-in tests in `cmd/brine` start Brine's own
agent the way Brine does, against a real engine:

- `TestBrinesOwnAgentPlansOnARealEngine` uploads and plans a synthetic stack and
  checks that planning made no container.
- `TestBrinesOwnAgentKeepsRelativeBinds` deploys a stack with a relative bind
  mount, deploys it again from a new upload, and removes what it made.

They skip unless `BRINE_DEPLOY_TEST_HOST` names a throwaway engine's `unix://`
socket. Set `BRINE_DEPLOY_TEST_KIND` to `docker` (the default) or `podman`, put
[Pkl 0.31.1](https://github.com/apple/pkl/releases/tag/0.31.1) on `PATH`, and
use a machine whose engine sees its temporary folder at the same path:

```sh
BRINE_DEPLOY_TEST_HOST=unix:///var/run/docker.sock BRINE_DEPLOY_TEST_KIND=docker \
  go test ./cmd/brine -run '^TestBrinesOwnAgent' -count=1 -v
```

Never point them at an engine that runs anything you keep. The **Released Dill
pair on real Docker** workflow runs both on a GitHub-hosted runner's native
Docker, after checking that the module Brine links is v0.28.0 and that its
schema matches the released `dill@0.28.0.zip`. It fails if either test skips.

## Vendored goldens

`internal/dill/testdata/dill-<version>/` holds Dill's published fixtures for the release the `Dockerfile` bundles; its README names the tag and commit. These tests run in `go test ./...` without a Dill binary.

- `serve/` and `operation/` are read by the served-project tests, which must refuse `dill.operation/1` results, including successful ones.
- The other sets (`cli`, the agent sets, `prepared-update`, `preflight`) lost their decoders with the local runner and HTTPS targets. They stay vendored because Dill's manifest lists them, and `TestGoldenManifestSets` fails when a new set appears.

### Refresh on a Dill bump

After changing `DILL_VERSION` in the `Dockerfile`, run:

```sh
make dill-goldens DILL=/path/to/dill
go test ./...
```

The target reads the `v<version>` tag from that checkout, replaces the vendored directory and updates the test paths.
