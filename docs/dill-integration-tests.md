# Dill tests in Brine

Brine uses Dill as a library, from `dill/` of the same commit: Brine's own agent and the agent on paired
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
Docker, for every pull request. It fails if either test skips. (Its name is from
when Dill was a separate release.)

Dill's own engine tests are described in [its README](../dill/README.md#testing).
On GitHub they run when `dill/`, the agent code or `go.mod` changes; the check
named **Dill** reports for every pull request.

## The boundary

Brine may import `dill/host` and nothing else of Dill, and Dill imports nothing of
Brine, so that it can be used without it. The compiler refuses `dill/internal`;
`TestBrineAndDillMeetAtHostOnly` covers the rest.

## Golden files

Brine's tests read Dill's golden files in place; `dill/testdata/golden/manifest.json`
lists them. They run in `go test ./...` without a `dill` program.

- `serve` and `operation` are read by the served-project tests, which must refuse
  `dill.operation/1` results, including successful ones.
- The other sets lost their decoders in Brine with the local runner and HTTPS
  targets. `TestGoldenManifestSets` fails when a new set appears.
