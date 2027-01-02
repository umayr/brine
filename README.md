# Brine

[![CI](https://github.com/umayr/brine/actions/workflows/ci.yml/badge.svg)](https://github.com/umayr/brine/actions/workflows/ci.yml)

**A typed, safe way to run your container stacks**, on one machine or several,
with Docker or Podman.

Brine is a self-hosted web UI and REST API. You write a stack in
[Pkl](https://pkl-lang.org), a configuration language with types, instead of
YAML. You see what a deploy will change before it runs, and Brine tells you what
really happened after.

> **Brine is experimental.** It is under heavy development and one release may
> break what the last one did. Try it on something you can afford to lose, and
> keep your own backups.

**[Documentation](https://brine.umayr.ca/)** · [Install](https://brine.umayr.ca/start/install/) ·
[Your first stack](https://brine.umayr.ca/start/first-stack/) · [Security](https://brine.umayr.ca/access/security/)

## Why Brine

Most of us run our services the same way: a folder of YAML files, `compose up`,
and hope. It works until an update takes a service down, a typo starts an empty
database, or a deploy dies halfway and nobody can say what is running.

### YAML is the wrong language for this

It is a data format, asked to do the job of a language. Compose checks the names
of settings, but it accepts all of these:

| In the file | With Compose | With Brine |
|---|---|---|
| `restart: allways` | Accepted; the engine refuses it at start | Refused: only `"no"`, `"always"`, `"on-failure"` or `"unless-stopped"` |
| Two services on host port 8080 | Accepted; the second fails to start | Refused, naming both services |
| `mem_limit: 512` | Accepted as 512 **bytes** | Refused: write `512.mib` |
| `image: app:${TAG}` with `TAG` unset | A warning, then `app:` | Refused |
| `VERSION: 1.10` | Becomes `1.1` | Refused: write `"1.10"` |
| A bind folder that does not exist | Can be created, empty, and the service starts on it | The review shows it and disables Apply |

Pkl also gives you what a language should: you define something once and reuse
it, with no anchors or copied blocks, and its editor plugins know every setting.

```pkl
local webApp: Service = new {
  image = "unset"
  memLimit = 256.mib
  noNewPrivileges = true
}

name = "media"
services {
  ["books"] = (webApp) {
    image = "ghcr.io/example/books:2.4"
    ports { ["web"] { target = 8080; published = 8081 } }
  }
  ["comics"] = (webApp) {
    image = "ghcr.io/example/comics:1.9"
    memLimit = 1.gib
    ports { ["web"] { target = 8080; published = 8082 } }
  }
}
```

### Deploying should not be a leap of faith

Tools that wrap Compose can tell you that a command failed. Brine has its own
engine, [Dill](dill/README.md), so it knows each step:

- **Before:** you approve a plan, field by field. If the stack or the host
  changed since, it does not run.
- **During:** a service's data can be saved before its image changes. If the
  deploy fails, the old containers can be put back.
- **After:** you get a result for each container. When it cannot be known, Brine
  says **unknown** and waits for you. It does not guess.
- **Later:** you can go back to an earlier deploy with the images it ran, and see
  when a host no longer matches what you deployed.

Podman is supported directly, not through a Docker alias. There is no database to
run, and hosts connect out to Brine, so they open no port.

### When not to use it

- You want to keep your Compose files as they are. Brine
  [converts them](https://brine.umayr.ca/start/from-compose/), once, and does
  not run them.
- You need image builds, Swarm or Kubernetes.
- You need something long proven. Brine is young: try it on a stack you can
  afford to lose first, and keep backups.

Dill is also a command-line program that works without Brine. `brinectl` works
with a running Brine from a terminal and needs no engine. All three live in this
repository and share one version.

## Try it

You need Docker 26 or newer, or Podman 4.9 or newer. **Access to the engine's
socket is root access to the host**, so read about
[security](https://brine.umayr.ca/access/security/) before you open Brine to others.

```sh
sudo install -d -m 0700 /var/lib/brine
docker run -d --name brine --restart unless-stopped --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /var/lib/brine:/var/lib/brine \
  -v /var/lib/dill/secrets:/var/lib/dill/secrets \
  ghcr.io/umayr/brine:v0.55.0 --bind 0.0.0.0 --data-dir /var/lib/brine
docker logs brine   # the password and API token, shown once
```

Then open <http://localhost:8080>. [Install](https://brine.umayr.ca/start/install/) also has
Compose, Unraid, Podman and systemd.

Working with a coding agent? Give it the [guide for agents](docs/agents.md). It can
propose changes with a token or over MCP; only a person deploys them.

## Development

To build from source you need Go 1.26+, Node.js 22+ and npm.

```sh
make build        # web assets and binaries into bin/
make run          # build and run with --dev
make test
make test-race
make vet
npm ci && npx playwright install chromium && npm run test:ui
```

Plain `go` commands need the build tags in the `Makefile`. See
[UI components](docs/ui-components.md) and
[Dill tests](docs/dill-integration-tests.md).
A pull request gets a note, never a failure, on a Go function it leaves harder to
follow; `scripts/complexity-hint.sh origin/main` says the same locally.

Browser tests start their own fixtures on localhost ports 18082–18285. Set
`BRINE_TEST_PORT_BASE` (default 18000) to run a second copy, and
`PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` to use another browser.
`go run ./cmd/brine-fixture` serves a read-only UI with sample data and no
engine on <http://127.0.0.1:18082>.

To build your own image: `docker build -t brine .` (build args `VERSION` and
`PKL_VERSION`). Without a release version in `VERSION`, also set `--agent-image`
to pair other hosts.

## More

- [Roadmap](ROADMAP.md)
- [Dill](dill/README.md), the engine and command-line program
- The documentation is on the [`site`](https://github.com/umayr/brine/tree/site)
  branch
