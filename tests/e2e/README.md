# End-to-end suite

A real Brine on a real engine. It decides whether a build can be released;
pull requests are merged on the fast tests. `.github/workflows/e2e.yml` runs it
on pushes to `next` and by hand: Docker on amd64 and arm64, Podman rootful and
rootless.

Name the engine. There is no default, and the Docker contexts `orbstack` and
`default` are refused:

```sh
python3 tests/e2e/run.py --docker-context NAME              # every case
python3 tests/e2e/run.py --docker-context NAME git goback   # some cases
python3 tests/e2e/run.py --podman-socket unix:///run/user/1000/podman/podman.sock
python3 -m unittest discover -s tests/e2e                   # the harness, no engine
```

Use a disposable engine. Brine gets its socket, the paired case runs a
privileged Docker-in-Docker container, and ports from `BRINE_TEST_PORT_BASE`
(22000) are published on 127.0.0.1, which must be reachable from where you run
it; keep them below the ports the machine uses for outgoing connections. The run
builds this checkout's image unless `--image` names one, and needs `go` to find
the `dill.pkl` of a release before v0.32.0.

Each case has its own Brine, stacks and images, all named after the run, and
removes them by name when it ends. Pulled base images stay.

A skipped case is listed as skipped with its reason. On Podman the paired agent
needs `--paired-podman-socket`, the rootless socket beside a rootful one or the
other way round; without it that case is skipped and the upgrade case does not
cover pairing.

Podman needs `localhost:22001` (the port base plus 1) configured as an insecure
registry, and `localhost:22002` must not be.
