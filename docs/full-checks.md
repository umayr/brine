# Full checks on one machine

For contributors. `scripts/full-checks.sh` runs what needs real Docker and Podman
before a release: Dill's integration tests and real stacks on Docker, rootful and
rootless Podman, Brine's own agent, the [end-to-end cases](../tests/e2e/README.md)
(including the upgrade from the last release) and the packaged image checks.

```sh
scripts/full-checks.sh            # everything
scripts/full-checks.sh --list     # the parts
scripts/full-checks.sh agent e2e-docker
```

The commands of each part are written only in the script; the **Full checks**
workflow runs them from it too.

**Use a machine with nothing to keep.** The script refuses to start when an engine
has containers. It needs Linux, Go, Node, Docker, Podman, the pinned Pkl, `jq`,
and `sudo` without a password. Without Git history it reads the last release from
the public repository.

A full run takes well over an hour, most of it Dill's integration tests.
`DILL_TEST_RUN` narrows those, to run them in pieces:
`DILL_TEST_RUN='^TestHost'` and `DILL_TEST_RUN='^Test([^H]|H[^o])'` are about
half each.

It starts its own two Podman services and Docker context and removes them. The
three engines run side by side; a part holds its engines for itself. What a part
left behind is named and removed, so run nothing else on the engines meanwhile.
Pulled base images and the build cache stay.

It ends with a table: passed, failed or skipped, and why. Exit status 0 is all
passed, 1 a failure, 2 something skipped. Logs stay in the folder it prints.

## What only GitHub runs

- The checks that need no engine (`make build test vet`, `ci.yml`).
- arm64, and Dill's offline tests on macOS.
- Ubuntu's Podman 4.9. The script adds rootful Podman integration tests, which
  the workflow does not run.
