# Brine

[![CI](https://github.com/umayr/brine/actions/workflows/ci.yml/badge.svg)](https://github.com/umayr/brine/actions/workflows/ci.yml)

**A typed, safe way to run your container stacks**, on one machine or several,
with Docker or Podman.

Brine is a self-hosted web UI and REST API. You write a stack in
[Pkl](https://pkl-lang.org), a configuration language with types, instead of
YAML. You see exactly what a deploy will change before it runs, and Brine tells
you what really happened after.

## Why

**YAML is a weak language for this job.** It has no types of its own and no real
way to reuse or compute anything, so mistakes show up when the containers start,
or later. A Brine stack is checked before anything is touched:

```text
Cannot find property `restrat` in object of type `dill#Service`.
Expected value of type `"no"|"always"|"on-failure"|"unless-stopped"`, but got `"allways"`.
services "api" and "web" both publish host port 8080/tcp
```

**Deploying should not be a leap of faith.**

- You approve a plan, field by field. If the stack or the host changed since, it
  does not run.
- A failed deploy can put the old containers back.
- A service's data can be saved before its image changes.
- When the outcome is not known, Brine says **unknown** and waits for you. It
  does not guess.

[Dill](dill/README.md) is the engine that does this. It is a command-line program
that also works without Brine. Both live in this repository and share one
version. Already on Compose? [Convert a stack](dill/docs/move-from-compose.md).

## What you can do

- Write a stack in the editor, or clone it from Git, and [review a plan before anything changes](docs/deploying.md).
- Update images, roll back a failed deploy, [go back](docs/going-back.md) to an earlier one.
- Save a service's data before an update and [restore it](docs/snapshots.md); [back up a stack daily](docs/stack-backups.md).
- Deploy to [other hosts](docs/hosts.md) through an agent that needs no open port.
- [Deploy on push](docs/git.md), schedule actions and send [webhooks](docs/webhooks.md).
- Read [containers, logs, images, networks and volumes](docs/containers.md), and open a console.
- Write [secrets](docs/secrets.md) from Vault or Infisical to the target.
- Scrape [Prometheus metrics](docs/metrics.md), read the [audit log](docs/audit-log.md).

One owner account. No other users or roles.

## Requirements

- Docker or Podman. Deploying needs a local `unix://` engine socket; with any
  other address Brine only reads, and logs why.
- Pkl and `git`, both in the container image. The image also holds the `dill`
  program.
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
  ghcr.io/umayr/brine:v0.32.0 --bind 0.0.0.0 --data-dir /var/lib/brine
docker logs brine   # the generated password and API token, printed once
```

- **Mount the data folder at the same path inside and outside**, and name it
  with `--data-dir`. Stacks keep relative bind mounts and delivered files under
  it, and the engine looks for them at that path on the host. With a named
  volume or two different paths, the review of such a stack fails.
- The same goes for `/var/lib/dill/secrets`, which holds
  [secret files](docs/secrets.md).
- `--bind 0.0.0.0` is needed inside the container. Publish only to loopback, or
  put a TLS proxy in front and add `--secure-cookies`.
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
loginctl enable-linger
sudo install -d -m 0700 -o "$(id -u)" /var/lib/brine
podman run -d --name brine --restart always --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v "/run/user/$(id -u)/podman/podman.sock:/run/podman/podman.sock" \
  -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v0.32.0 --bind 0.0.0.0 --data-dir /var/lib/brine \
  --engine podman --engine-socket unix:///run/podman/podman.sock
```

Rootful: enable `podman.socket` and `podman-restart.service` without `--user`,
create the folder without `-o`, run with `sudo podman`, mount
`/run/podman/podman.sock`, and create and mount `/var/lib/dill/secrets` too.

Rootless Podman cannot use [secret files](docs/secrets.md).

## systemd

Releases hold no `brine` binary, so build it: `make build`. You also need Pkl.

```sh
sudo useradd --system --home /var/lib/brine --shell /usr/sbin/nologin brine
sudo usermod -aG docker brine
sudo install -m 0755 bin/brine bin/dill /path/to/pkl /usr/local/bin/
sudo install -m 0644 packaging/brine.service /etc/systemd/system/
sudo install -d -m 0750 /etc/brine
sudo install -m 0600 packaging/brine.env.example /etc/brine/brine.env
sudo editor /etc/brine/brine.env   # set BRINE_AUTH_PASSWORD
sudo systemctl daemon-reload
sudo systemctl enable --now brine
```

The unit runs Brine as an ordinary user with data in `/var/lib/brine`. It cannot
write root-owned secret files, so use the container for stacks with secrets.
For Podman, edit `User`, `Group`, `ExecStart` and the socket.

## First login

Open <http://localhost:8080>. On first start Brine prints a generated password
(user `admin`) and API token **once**; only their hashes are kept, in
`credentials.json` (mode 0600). Change them in **Settings → General**, or set
`BRINE_AUTH_PASSWORD` and `BRINE_API_TOKEN`.

**Forgotten password:** stop Brine and reset it as the user that runs it:

```sh
brine --reset-owner-password --data-dir /var/lib/brine
```

```sh
docker stop brine
docker run --rm --entrypoint brine -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v0.32.0 --reset-owner-password --data-dir /var/lib/brine
docker start brine
```

It prints a new password once, keeps the user name and API token, and revokes
the [metrics key](docs/metrics.md). It takes no other flags. A password set by
flag or environment is changed there instead.

## First stack

1. **Stacks → New stack**: write it here, clone it from Git, or pick a ready-made
   one ([recipes](docs/recipes.md)).

   ```pkl
   amends "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl"

   config {
     name = "my-app"
     engine = "docker"
     services {
       ["web"] {
         image = "nginx:alpine"
         ports { new Port { target = 80; published = 8080 } }
       }
     }
   }
   ```

   Keep `config.name` equal to the stack's name, and `engine` equal to the
   target's engine; Brine refuses to plan a mismatch. Change `published` if
   Brine is on port 8080.
2. **Plan**, read the review, then **Apply**. See [deploying](docs/deploying.md)
   and [removing](docs/removing.md).

## Data folder

Brine keeps everything in `--data-dir`, which must be private: see
[data folder rules](docs/security.md#data-folder). [Back it up](docs/control-plane-recovery.md).

## Flags

`brine --help` prints them. Paired hosts run `brine agent`, with
[its own flags](docs/hosts.md#agent-flags).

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
| `--console` | off | [Console](docs/containers.md#console) on this machine |
| `--agent-image` | this release's | Image that paired hosts run |
| `--auth-user` (`BRINE_AUTH_USER`) | stored, or `admin` | Owner user name |
| `--auth-password` (`BRINE_AUTH_PASSWORD`) | generated | Owner password |
| `--api-token` (`BRINE_API_TOKEN`) | generated | API bearer token |
| `--secure-cookies` | off | `Secure` session cookie; use behind TLS |
| `--no-auth` | off | No sign-in or CSRF. Loopback only, development only |
| `--session-ttl` | `12h` | Login lifetime |
| `--request-timeout` | `30s` | Ordinary requests |
| `--deploy-timeout` | `30m` | Deploy, teardown and Git commands |
| `--webhooks-enabled` | off | [Webhooks](docs/webhooks.md) and schedules |
| `--webhooks-max-pending` | `10000` | Pending deliveries, 1–100000 |
| `--webhooks-retention` | `168h` | History kept, 24h–2160h |
| `--webhooks-allow-private-cidr` | none | Private receiver subnet; repeatable |
| `--backup-dir` | off | [Snapshots of Brine](docs/control-plane-recovery.md) |
| `--backup-interval` | `0` (manual) | At least `1m` |
| `--backup-keep` | none | Required with `--backup-dir`, at least 1 |
| `--restore-drill`, `--restore-drill-dir` | | [Check a snapshot](docs/control-plane-recovery.md#restore-drill), then exit |
| `--audit-dir` | `<data-dir>/audit` | [Audit log](docs/audit-log.md) folder |
| `--audit-max-bytes` | 4 MiB | 64 KiB to 32 MiB |
| `--source-history-dir`, `--source-history-key` | off | [Source history](docs/source-history.md) archive and key |
| `--source-history-max-objects` | `100` | At most 512 |
| `--source-history-max-bytes` | 256 MiB | At most 512 MiB |
| `--init-source-history` | | Initialize an empty archive, then exit |
| `--metrics` | off | `GET /metrics` for [Prometheus](docs/metrics.md) |
| `--metrics-history-enabled` | off | [Host charts](docs/metrics.md#metrics-history) |
| `--metrics-history-dir` | data folder | Existing folder for the database |
| `--metrics-history-max-pages` | no limit | Stop recording at this many 4 KiB pages |
| `--reset-owner-password` | | New password, then exit (with `--data-dir` only) |
| `--dev` | off | Serve templates and static files from the repository |
| `--version`, `--print-schema` | | Print the version, or the schema new stacks amend |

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

Browser tests start their own fixtures on localhost ports 18082–18276. Set
`BRINE_TEST_PORT_BASE` (default 18000) to run a second copy, and
`PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` to use another browser.
`go run ./cmd/brine-fixture` serves a read-only UI with sample data and no
engine on <http://127.0.0.1:18082>.

## More

- [Documentation index](docs/README.md)
- [REST API](docs/api.md)
- [Known limits](docs/known-limits.md)
- [Roadmap](ROADMAP.md)
