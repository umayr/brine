# Full checks on one machine

For contributors. `scripts/full-checks.sh` runs what needs real Docker and Podman
before a release: Dill's integration tests and real stacks on Docker, rootful and
rootless Podman, moving a stack's data between them, the off-machine backup
blocks, Brine's own agent, the
[end-to-end cases](../tests/e2e/README.md) (including the upgrade from the last
release), a reboot with late storage (engines of its own, in containers) and the
packaged image checks.

```sh
scripts/full-checks.sh            # everything
scripts/full-checks.sh --list     # the parts
scripts/full-checks.sh agent e2e-docker
```

The commands of each part are written only in the script; the **Full checks**
workflow runs them from it too.

The real stacks here are the short set. The others, among them the upgrade from
the last release (S12b), run in **Full checks** on GitHub, and alone with
**Dill real stacks (full set)**.

**Use a machine with nothing to keep.** The script refuses to start when an engine
has containers. It needs Linux, Go, Node, Docker, Podman, the pinned Pkl, `jq`,
and `sudo` without a password. Without Git history it reads the last release from
the public repository.

Two settings of the machine matter:

- **A mirror for Docker.** Docker Hub refuses pulls without an account after 100
  in six hours, which fails a run. Put this in `/etc/docker/daemon.json` (add the
  key to what is there) and restart Docker; it asks Google's public copy of
  Docker Hub first, and Docker Hub for what that lacks. The script warns without
  it, and sets the same up for Podman itself.

  ```json
  { "registry-mirrors": ["https://mirror.gcr.io"] }
  ```

- **A shared `/`**, which a bind mount's propagation needs. Where the system
  leaves it private, as WSL can, share it at every boot before anything starts
  Podman: `mount --make-rshared /`. A rootless Podman that started earlier keeps
  `/` private until `podman system migrate` or a reboot, and the script refuses to
  start with such a one.
A full run on one machine takes well over an hour, most of it Dill's integration
tests (13 minutes on Docker, 35 on Podman). The end-to-end cases take 15 to 25
minutes on each engine, the image and real stacks a few each. On a busy machine
all of it takes longer and some tests run out of time: run those again alone.
`DILL_TEST_FEATURE=networks` runs the integration tests of one feature;
`dill/test/integration/features_list_test.go` names the features and their files. On
GitHub `scripts/podman-features.sh` runs them side by side, each on a Podman of its
own. `DILL_TEST_RUN` takes the names of tests.

It starts its own two Podman services and Docker context and removes them. The
three engines run side by side; a part holds its engines for itself, as some
tests compare everything an engine has. What a part left behind is named and
removed, so run nothing else on the engines meanwhile. Pulled base images and the
build cache stay.

A `dill-state` volume on an engine means a Dill host agent claims it. The parts
that run Dill there are skipped. Remove the volume only if no agent uses it.

It ends with a table: passed, failed or skipped, and why. Exit status 0 is all
passed, 1 a failure, 2 something skipped. Logs stay in the folder it prints.

## What only GitHub runs

- The checks that need no engine (`make build test vet`, `ci.yml`).
- Building the released programs and running them in an empty container without
  network, with the schema in them compared to the published package. Run it alone: `scripts/full-checks.sh step release-files`.
- arm64, and Dill's offline tests on macOS.
- Ubuntu's Podman 4.9. The script adds rootful Podman integration tests, which
  the workflow does not run.
