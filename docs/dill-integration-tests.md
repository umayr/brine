# Dill tests in Brine

For contributors. Brine builds Dill's `host` package into its own agent and the
paired-host agent. Three opt-in tests in `cmd/brine` run Brine's own agent against a
real engine:

- `TestBrinesOwnAgentPlansOnARealEngine` uploads and plans a synthetic stack and
  checks that no container was made.
- `TestBrinesOwnAgentKeepsRelativeBinds` deploys a stack with a relative bind,
  redeploys from a new upload and removes what it made.
- `TestBrinesOwnAgentBringsInPartOfAComposeApp` makes a stack of two services of a
  Compose app, takes it through deploy, down and teardown, and checks that the
  service left behind, the shared network and the volumes are untouched.

They skip unless `BRINE_DEPLOY_TEST_HOST` is a throwaway engine's `unix://`
socket. `BRINE_DEPLOY_TEST_KIND` is `docker` (default) or `podman`. Put Pkl
0.31.1 on `PATH`, and use an engine that sees the temporary folder at the same
path. **Never point them at an engine with anything you keep.**

```sh
BRINE_DEPLOY_TEST_HOST=unix:///var/run/docker.sock BRINE_DEPLOY_TEST_KIND=docker \
  go test ./cmd/brine -run '^TestBrinesOwnAgent' -count=1 -v
```

Plain `go` commands need the build tags in the `Makefile`. The workflow
**Brine's agent on real Docker** runs them on every pull request and fails if one
skips. Dill's own engine tests are in [its README](../dill/README.md#testing), and
the end-to-end suite in [tests/e2e](../tests/e2e/README.md). [Full checks on one
machine](full-checks.md) runs all of them.

## The boundary

Brine may import `dill/host` and nothing else of Dill; Dill imports nothing of
Brine. `TestBrineAndDillMeetAtHostOnly` checks this. Brine's tests read Dill's
golden files (`dill/testdata/golden/manifest.json`) in place.
