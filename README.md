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
  [converts them](docs/deploying.md#start-from-a-compose-file), once, and does
  not run them.
- You need image builds, Swarm or Kubernetes.
- You need something long proven. Brine is young: try it on a stack you can
  afford to lose first, and keep backups.

Dill is also a command-line program that works without Brine. Both live in this
repository and share one version.

## What you can do

- Write a stack in the editor, pick one from the [app catalog](docs/catalog.md), [bring in](docs/deploying.md#bring-in-a-running-app) an app that already runs, or [add every stack](docs/git.md#a-repository-with-many-stacks) of a Git repository.
- [Review a plan](docs/deploying.md) before anything changes.
- Update images, by hand or [by a rule for each stack](docs/deploying.md#updates-by-themselves), roll back a failed deploy, [go back](docs/going-back.md) to an earlier one.
- Save a service's data before an update and [restore it](docs/snapshots.md); [back up a stack daily or weekly](docs/stack-backups.md).
- Deploy to [other hosts](docs/hosts.md) through an agent that needs no open port.
- [Deploy on push](docs/git.md), schedule actions, [run one over several stacks](docs/runs.md) and get [alerts](docs/alerts.md).
- Read [containers, logs, images, networks and volumes](docs/containers.md), and open a console.
- Write [secrets](docs/secrets.md) from Vault or Infisical to the target.
- Scrape [Prometheus metrics](docs/metrics.md), read the [audit log](docs/audit-log.md).

One owner has a password. Others sign in [through a provider](docs/sign-in.md#sign-in-through-a-provider) as
viewer, deployer or owner, and a stack can
[need a second person](docs/deploying.md#needs-a-second-person) to approve a deploy.

Working with a coding agent? Give it the [guide for agents](docs/agents.md). It can
propose changes with a token or over MCP; only a person deploys them.

## Requirements

- Docker 26 or newer, or Podman 4.9 or newer, on every host. Deploying needs a
  local `unix://` engine socket; with any other address Brine only reads, and logs
  why.
- Pkl and `git` (2.36 or later for the [versions of a stack's
  files](docs/source-history.md)). The released `brine` and the image hold Pkl
  (`brine licenses` prints its
  [licence and notice texts](dill/internal/loader/licenses/)); the image holds
  `git` and the `dill` program too.
- To build from source: Go 1.26+, Node.js 22+ and npm.

**Access to the engine socket is root access to the host.** Read the
[security model](docs/security.md) before exposing Brine.

## Docker

Use a version tag or digest from the
[releases](https://github.com/umayr/brine/releases), not `latest`. Images are
`ghcr.io/umayr/brine`, for amd64 and arm64.

```sh
sudo install -d -m 0700 /var/lib/brine
docker run -d --name brine --restart unless-stopped --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /var/lib/brine:/var/lib/brine \
  -v /var/lib/dill/secrets:/var/lib/dill/secrets \
  ghcr.io/umayr/brine:v0.46.1 --bind 0.0.0.0 --data-dir /var/lib/brine
docker logs brine   # the generated password and API token, printed once
```

- **Mount the data folder at the same path inside and outside**, and name it
  with `--data-dir`. Stacks keep relative bind mounts and delivered files under
  it, and the engine looks for them at that path on the host. With a named
  volume or two different paths, the review of such a stack fails.
- The same goes for `/var/lib/dill/secrets`, which holds
  [secret files](docs/secrets.md).
- The image does not start without a data folder on a mount.
- `--bind 0.0.0.0` is needed inside the container. Publish only to loopback, or
  put a TLS proxy in front and add `--secure-cookies`.
- Webhooks and [alerts](docs/alerts.md), a week of
  [host charts](docs/metrics.md#metrics-history) and a daily
  [snapshot of Brine](docs/control-plane-recovery.md), keeping seven, are on.
  Prometheus and the console are off. An owner switches each one in **Settings**,
  the console on the page of Brine's own host.
- Snapshots hold Brine's stacks and keys, not your apps' data. They are in
  `backups` in the data folder, on the same disk and unencrypted: copy them
  elsewhere, or name another disk with `--backup-dir`.
- `--stop-timeout 200` (Compose: `stop_grace_period: 200s`) lets running deploys
  finish: Brine waits up to about 3 minutes. A deploy cut off is **unknown**.
- The health check runs `brine healthcheck` and follows `--port` and `--bind`.
  It reads a file in `/tmp`, so with `--read-only` add `--tmpfs /tmp`. Podman
  runs health checks only from Docker-format images.

To build your own image: `docker build -t brine .` (build args `VERSION` and
`PKL_VERSION`). Without a release version in `VERSION`, also set
`--agent-image` to pair other hosts.

### Unraid

`/` and `/var/lib` are in RAM, so a reboot loses them. Use folders on the pool,
at the same path inside and outside: for example `/mnt/cache/appdata/brine`
(mount and `--data-dir`) and `/mnt/cache/appdata/brine-secrets` (mount and
`--secrets-dir`). In a paired host's command, move `/var/lib/brine-agent` the
same way and add `--state-dir <folder>`; its secrets are in `deploy` inside it.
Appdata Backup stops containers while it runs.

## Podman

Containers start at boot only with `--restart always` and the `podman-restart`
service enabled.

Rootless:

```sh
systemctl --user enable --now podman.socket podman-restart.service
sudo loginctl enable-linger "$USER"
sudo install -d -m 0700 -o "$(id -u)" /var/lib/brine
podman run -d --name brine --restart always --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v "/run/user/$(id -u)/podman/podman.sock:/run/podman/podman.sock" \
  -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v0.46.1 --bind 0.0.0.0 --data-dir /var/lib/brine \
  --engine podman --engine-socket unix:///run/podman/podman.sock
```

Rootful: enable `podman.socket` and `podman-restart.service` without `--user`,
create the folders without `-o`, run with `sudo podman`, mount
`/run/podman/podman.sock`, and create and mount `/var/lib/dill/secrets` too.

Rootless Podman cannot use [secret files](docs/secrets.md).

## systemd

From v0.42.0 a release has `brine-<os>-<arch>` for linux and darwin, amd64 and
arm64: one file, with the Pkl it uses inside. You also need Docker, `git` and
`ca-certificates`. Pkl needs glibc: on Alpine and other systems without it, use
the [image](#docker).

```sh
version=v0.46.1   # the release to install
arch=amd64        # or arm64
release=https://github.com/umayr/brine/releases/download/$version
source=https://raw.githubusercontent.com/umayr/brine/$version/packaging
curl -fsSL --remote-name-all $release/brine-linux-$arch $release/SHA256SUMS \
  $source/brine.service $source/brine.env.example
sha256sum --check --ignore-missing SHA256SUMS
```

Only if that says `OK`:

```sh
sudo install -m 0755 brine-linux-$arch /usr/local/bin/brine
sudo useradd --system --home /var/lib/brine --shell /usr/sbin/nologin brine
sudo usermod -aG docker brine
sudo install -m 0644 brine.service /etc/systemd/system/
sudo install -d -m 0750 /etc/brine
sudo install -m 0600 brine.env.example /etc/brine/brine.env
sudo editor /etc/brine/brine.env   # your own password, or leave it
sudo systemctl daemon-reload
sudo systemctl enable --now brine
sudo journalctl -u brine   # the generated password and API token, printed once
```

The unit runs Brine as an ordinary user with data in `/var/lib/brine`. It cannot
write root-owned secret files, so use the container for stacks with secrets.
For Podman, edit `User`, `Group`, `ExecStart` and the socket.

At its first start `brine` unpacks its Pkl to `<data-dir>/pkl`, which must allow
programs to run. `DILL_PKL_PATH` names another `pkl`. The log says which is used.

On macOS the file needs `chmod +x`; downloaded with `curl`, it then starts as it
is.

## First login

Open <http://localhost:8080>. On first start Brine prints a generated password
(user `admin`) and API token **once**; only their hashes are kept, in
`credentials.json` (mode 0600). Change them in **Settings → General**, or set
`BRINE_AUTH_PASSWORD` and `BRINE_API_TOKEN`. Other settings can also be kept
[in a file](docs/settings-file.md) that Brine reads when it starts.

**Forgotten password:** stop Brine and reset it as the user that runs it:

```sh
brine --reset-owner-password --data-dir /var/lib/brine
```

```sh
docker stop brine
docker run --rm --entrypoint brine -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v0.46.1 --reset-owner-password --data-dir /var/lib/brine
docker start brine
```

It prints a new password once, keeps the user name and API token, and revokes
the [metrics key](docs/metrics.md). It takes no other flags. A password set by
flag or environment is changed there instead. A
[second factor](docs/sign-in.md#a-second-factor) stays.

## First stack

**Stacks → New stack** (the Dashboard, while there is none):

- **An app from the list** ([catalog](docs/catalog.md)): pick it, fill its short
  form, **Create**.
- **Paste Compose:** paste the file or files of a Compose, Portainer or
  [Quadlet](dill/docs/move-from-quadlet.md) app, name the stack, say whether it
  runs now, **Convert**, read the recipe, then create it. Compose `secrets` are
  [added by hand](docs/deploying.md#secrets-in-a-compose-file).
- **Bring in:** take over what runs on the host now.
- **Clone Git:** take the files from a [repository](docs/git.md).
- **Write Pkl:** name it, edit the file it starts with, **Create**.

```pkl
amends "dill:schema@0.45.0"

name = "my-app"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    ports { ["web"] { target = 80; published = 8081 } }
  }
}
```

Then read the **Plan** and press **Apply** ([deploying](docs/deploying.md)).

- Brine has port 8080, so publish apps on another.
- `name` is the stack's name, and `engine` can be left out.
- A plan that fails a check says what to fix. After a failed deploy, press its
  red line on **Overview** to read why.
- **Restore** puts earlier files back; it deploys nothing.

## Data folder

Brine keeps everything in `--data-dir`, which must be private: see
[data folder rules](docs/security.md#data-folder). [Back it up](docs/control-plane-recovery.md).

**Before you upgrade**, copy it: an older Brine may refuse what a newer one
wrote. See [upgrading and going back](docs/upgrading.md).

## Flags

`brine --help` prints them. Paired hosts run `brine agent`, with
[its own flags](docs/hosts.md#agent-flags).

Where a flag says "Settings", an owner switches it there; a flag or the
[settings file](docs/settings-file.md) fixes it instead.

| Flag | Default | Meaning |
|---|---|---|
| `--port` | `8080` | HTTP port |
| `--bind` | `127.0.0.1` | Listen IP (a literal address) |
| `--data-dir` | `~/.brine` | Brine's state. One Brine per folder |
| `--engine` | `docker` | `docker` or `podman` |
| `--engine-socket` | found per engine | e.g. `unix:///var/run/docker.sock` |
| `--secrets-dir` | `/var/lib/dill/secrets` | Where Dill reads [secret files](docs/secrets.md) |
| `--secret-providers` | none | Absolute path of the provider policy ([secrets](docs/secrets.md)) |
| `--keep-images` | `2` | Replaced images kept per service for [going back](docs/going-back.md). `0` keeps none; kept ones stay until a teardown |
| `--network-range` | `10.213.0.0/16` | Addresses for a new network, of a deploy or **New network**, [when the engine has none left](dill/docs/networks.md#when-the-engine-has-no-address-range-left). Join commands carry it |
| `--console` | off, its page in **Hosts** | [Console](docs/containers.md#console) on Brine's own host |
| `--agent-image` | this release's | Image that paired hosts run |
| `--auth-user` (`BRINE_AUTH_USER`) | stored, or `admin` | Owner user name |
| `--auth-password` (`BRINE_AUTH_PASSWORD`) | generated | Owner password |
| `--api-token` (`BRINE_API_TOKEN`) | generated | API bearer token |
| `--secure-cookies` | off | `Secure` session cookie; use behind TLS |
| `--trusted-proxy` | none | Reverse proxy (address or CIDR) whose `X-Forwarded-For` is [believed](docs/security.md#sign-in); repeatable |
| `--no-auth` | off | No sign-in or CSRF. Loopback only, development only |
| `--session-ttl` | `12h` | Login lifetime |
| `--public-url` | none | The address people open Brine at, for [passkeys](docs/sign-in.md#a-second-factor) and [sign-in through a provider](docs/sign-in.md#sign-in-through-a-provider) |
| `--oidc-…` | off | [Sign-in through a provider](docs/sign-in.md#sign-in-through-a-provider) |
| `--request-timeout` | `30s` | Ordinary requests |
| `--deploy-timeout` | `30m` | Deploy, teardown and Git commands |
| `--webhooks-enabled` | on, Settings | [Webhooks](docs/webhooks.md), schedules, [alerts](docs/alerts.md) and [starting apps again](docs/reliability.md) |
| `--webhooks-max-pending` | `10000` | Pending deliveries, 1–100000 |
| `--webhooks-retention` | `168h` | History kept, 24h–2160h |
| `--webhooks-allow-private-cidr` | none | Private receiver subnet; repeatable |
| `--backup-dir` | `<data-dir>/backups` | Folder for [snapshots of Brine](docs/control-plane-recovery.md). `""` turns them off |
| `--backup-interval` | `24h`, Settings | At least `1m`; `0` is by hand only. With `--backup-dir` and `--backup-keep`, by hand unless set |
| `--backup-keep` | `7`, Settings | At least 1 |
| `--restore-drill`, `--restore-drill-dir` | | [Check a snapshot](docs/control-plane-recovery.md#restore-drill), then exit |
| `--audit-dir` | `<data-dir>/audit` | [Audit log](docs/audit-log.md) folder |
| `--audit-max-bytes` | 4 MiB | 64 KiB to 32 MiB |
| `--metrics` | off, Settings | `GET /metrics` for [Prometheus](docs/metrics.md) |
| `--metrics-history-enabled` | on, Settings | [Host charts](docs/metrics.md#metrics-history) |
| `--metrics-history-dir` | data folder | Existing folder for the database |
| `--metrics-history-max-pages` | no limit | Stop recording while the file is at this many 4 KiB pages |
| `--reset-owner-password` | | New password, then exit (with `--data-dir` only) |
| `--reset-second-factor` | | Remove the [second factors](docs/sign-in.md#a-second-factor), then exit (with `--data-dir`, and `--audit-dir` if used) |
| `--dev` | off | Serve templates and static files from the repository |
| `--version`, `--print-schema` | | Print the version, or the schema new stacks amend |

**The source history of v0.39 and before is gone.** The
[versions](docs/source-history.md) that replace it need no flags and start empty.
Before you upgrade, take `--source-history-dir`, `--source-history-key`,
`--source-history-max-objects`, `--source-history-max-bytes` and
`--init-source-history` out of your command, or Brine does not start. Your archive
folder and key are left as they are. If an interrupted restore left a
`stacks/.source-restore-<name>` folder in the data folder, check that stack's files
before you deploy it: Brine no longer holds it.

## Development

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

Browser tests start their own fixtures on localhost ports 18082–18276. Set
`BRINE_TEST_PORT_BASE` (default 18000) to run a second copy, and
`PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` to use another browser.
`go run ./cmd/brine-fixture` serves a read-only UI with sample data and no
engine on <http://127.0.0.1:18082>.

## More

- [Documentation index](docs/README.md)
- [REST API](docs/api.md)
- [Signing in](docs/sign-in.md): a second factor, or a provider
- [Known limits](docs/known-limits.md)
- [Roadmap](ROADMAP.md)
