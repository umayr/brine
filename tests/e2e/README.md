# End-to-end suite

A real Brine on a real engine. It decides whether a build can be released; pull requests merge on the fast tests. `.github/workflows/e2e.yml` runs it before each release and by hand (Docker amd64 and arm64, Podman rootful and rootless). On one Linux machine, [`scripts/full-checks.sh`](../../docs/full-checks.md) runs it.

```sh
python3 tests/e2e/run.py --docker-context NAME              # every case
python3 tests/e2e/run.py --docker-context NAME git goback   # some cases
python3 tests/e2e/run.py --docker-context NAME data         # the cases of one feature
python3 tests/e2e/run.py --podman-socket unix:///run/user/1000/podman/podman.sock
python3 -m unittest discover -s tests/e2e                   # the harness, no engine
```

**Use a disposable engine.** Brine gets its socket, and the paired and move cases run a privileged Docker-in-Docker container. You must name the engine; the Docker contexts `orbstack` and `default` are refused.

- Ports from `BRINE_TEST_PORT_BASE` (`--port-base`, 22000) are published on 127.0.0.1, which must be reachable from where you run. Keep them below your outgoing-port range.
- The run builds this checkout's image unless `--image` names one. It needs git history to find the previous release.
- Cases run three at a time (`--jobs`). Each has its own Brine, stacks and images, removed by name afterwards; pulled base images stay.
- Skipped cases are listed with a reason. On Podman the paired agent needs `--paired-podman-socket` (the rootless socket beside a rootful one, or the reverse); without it that case and `move` are skipped and the upgrade case does not cover pairing.
- Podman needs `localhost:22001` and `localhost:22003` (port base + 1 and + 3) configured as insecure registries, and `localhost:22002` must not be.

Run `--help` for the other options.
