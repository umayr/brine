# Brine

> Brine rejects retired local Alpha and strict-secret workflows. Never delete protected state or bypass downgrade checks to force a legacy deployment.

See the [support matrix](docs/support-matrix.md) for current execution and recovery boundaries.
See the [roadmap](ROADMAP.md) for Brine's control-plane boundaries, the shared
Dill contracts, and phases. Planned capabilities are explicitly separate from the
features documented below; open issues track remaining acceptance.

[![CI](https://github.com/umayr/brine/actions/workflows/ci.yml/badge.svg)](https://github.com/umayr/brine/actions/workflows/ci.yml)

Brine is a small, self-hosted web control plane for [Dill](dill/README.md).
It gives Dill a UI, a REST API, a Pkl editor, and Git-backed stacks without turning
your homelab into a Kubernetes cluster.

Dill remains the source of truth for configuration and lifecycle. Brine stores stack
files and renders the UI. Both are in this repository and share one version;
Dill also works without Brine, as the `dill` program of each release. Plans,
deploys and other lifecycle actions go through Brine's agent, on this machine or a
paired host, which runs the Dill library;
Brine talks to the container engine directly for container and image views.

## Features

- **Stacks**: create, edit, validate, format, plan, deploy, update, stop, restart, and tear down.
- **Update**: pull newer images, review exactly what changes, then recreate, on this machine and on paired hosts. See [Updating a stack](#updating-a-stack).
- **Snapshots and restore**: save a service's data before an update replaces it, with your own command in a container or a script on the host, and put it back after a review. See [snapshots and restore](docs/snapshots.md).
- **Scheduled backups**: run one of a stack's manual jobs daily as its backup, and see when the last one did not succeed or is too old. No restore is tested. See [scheduled stack backups](docs/stack-backups.md).
- **Pkl editor**: CodeMirror with Pkl syntax highlighting, snippets, validate, and format.
- **Stack workspace**: Compose first, with Containers, Variables and History tabs. Plan asks the stack's agent, Brine's own for a stack on this machine, for Dill's diff of desired vs live state and opens it for review; applying sends that reviewed request once, and the stack's History keeps its record.
- **Source restore**: optionally retain private, encrypted checkpoints for eligible local stacks and restore a reviewed revision as a new revision without deploying. See [setup, limits and recovery](docs/source-history.md).
- **Self-backup**: opt-in consistent, hash-verified snapshots of Brine's own state, on demand or scheduled, with retention and a restore drill. See [setup, coverage and recovery](docs/control-plane-recovery.md).
- **Multi-file stacks**: entrypoint selection and additional `.pkl` files.
- **Git-backed stacks**: clone a repo/folder, pull, and push from writable workspaces. Auto-deploy pulls on an interval and deploys each new commit once for stacks that deploy through an agent; it is paused for a stack that cannot deploy.
- **Containers**: list, inspect, start/stop/restart, and stream logs over SSE. For a Dill-managed container on a local stack, Start, Stop and Restart run the Dill operation for that one service of its owning stack (same lock, history and secret refusals as stack actions; Dill decides dependencies), and refuse if the stack, its identity or the service labels cannot be confirmed. A Dill outcome that cannot be confirmed is shown as unknown, not success. **Emergency stop** is the explicit exception: it stops that one managed container directly through the engine and is logged. Unmanaged containers are controlled directly through the engine. Turn off Follow and Reload for a bounded snapshot; the viewer filters and keeps at most 1,000 lines and 1 MiB of log text. A live attachment runs for up to five minutes; after a disconnect, reload explicitly to read a fresh tail. Local Docker details show live CPU, engine-reported memory, cumulative network bytes, health and restarts. Sampling respects browser Live Updates preferences or can be refreshed manually; no metrics are retained. An [opt-in local Docker console](docs/local-container-console.md) is available for individually labeled, eligible unmanaged containers.
- **Networks & volumes**: read-only local inventory under **More**, with observed container attachments and advisory engine-reported unused candidates. Not a deletion or prune workflow.
- **Images**: list, pull, and remove. For a one-time authenticated pull, open **Private registry credentials** in the signed-in local pull dialog. Enter the exact explicit registry host (including port, if used) from the image reference, plus a username and password or token. This path does not accept Docker Hub credentials or implicit registry names. Brine passes the credential to the configured engine and does not save it or reuse it for Dill. Use a trusted HTTPS Brine session, engine, and registry; the engine controls TLS, mirrors, and token challenge destinations.
- **Recipes**: ready-made stacks (PostgreSQL, Redis, a web service) and reusable Pkl building blocks for the editor. A ready-made stack is created from a short form as `main.pkl` with its values in `inputs.pkl`; it only creates, never replaces, and deploys nothing. Secrets are named, never typed in; Redis reads its password on standard input, so it must be one line. PostgreSQL and Redis have health checks, so a failed update is noticed and can be rolled back; the web service has none. The first deploy of a stack asks before it uses a volume already on the host under the name it would give one (`<stack>_<volume>`), such as one Compose left.
- **Appearance settings**: browser-local theme, accent and table density, with live previews
  and reset under Settings → Appearance (`/settings`). The sibling Live Updates tab sets visible stack inventory polling (on by default, every 5 seconds; 5/10/30/60 seconds or manual).
- **Managed secrets**: Vault KV v2 and Infisical references per stack, written as Dill secret files; see [secrets](docs/secrets.md). The old secret broker is gone: [migrate its stacks](docs/broker-migration.md).
- **Managed secrets**: bind a stack's Dill secrets to Vault or Infisical references; Brine writes the files before Plan, Deploy, Start and Restart. Needs Dill 0.24.0 or later, which the image bundles. See [setup and limits](docs/secrets.md).
- **Auth**: owner and invited member sessions, CSRF protection, stack-scoped member roles, and bearer credentials for API clients.
- **Engine alignment**: refuses lifecycle actions when a stack declares a different engine
  than the one Brine is connected to.

### Updating a stack

**Update** on the stack page is owner-only and has two steps.

1. **Pull.** Brine asks the stack's host which images an update uses and lists them. **Pull images** pulls each one on that host, through its agent, showing progress. For a registry other than Docker Hub you can give a username and password or token; they are used for that registry's pulls only and are never stored, logged or audited.
2. **Review and apply.** The plan is made with pull policy `never`, so it shows the old and new image ID of every container that will be recreated, and applying it pulls nothing. If a tag has moved on the host since the review, Dill refuses the review and you update again. If nothing would change, the page says the stack is already up to date.

A pull that fails, or cannot be confirmed, stops the update before the plan and names the image; a refusal that is clearly a missing or wrong login says that a login is needed. Pulled images stay on the host when an update is cancelled or abandoned. A success is a deploy: it advances the deployed revision.

- A service with `pullPolicy = "never"` is not pulled for. A digest-pinned image stays at its digest.
- Update reads the images, their pull policy and platform from the host's plan, so it is offered only for an agent that reports them.
- A service that sets `platform` is pulled for that platform. An agent that cannot do that is not asked to: nothing is pulled beforehand, the review says so, the images are pulled as it is applied, and the plan cannot show newer images. Pulling at apply applies to every service, so such a stack that also has a service set to `pullPolicy = "never"` cannot be updated: Update names both and does nothing. Such an apply has no registry login, so an update that would need one there is refused before anything is pulled: pull the images on the host first, then Deploy.
- A job with `pullPolicy = "always"` is pulled again by Dill when its hook runs. The review does not show a job's image change.

Over the API, `POST /api/stacks/{name}/update/pull` (optional body `{"credentials":[{"registry":"…","username":"…","password":"…"}]}`, accepted only from a signed-in browser session with its CSRF header) pulls and answers `request_id`, `up_to_date`, `pulled`, `images`, `not_pulled`, `platform` and `plan`. `POST /api/stacks/{name}/update` with `{"request":"…"}` applies it. A plan that would take over a stack Brine did not deploy, or use volumes an earlier stack of the name left, is refused until you [confirm it by naming the volumes](docs/hosts.md#confirm-a-take-over-over-the-api), or review it on the page.

### Preflight checks

A deploy review shows what Dill checked on the host, such as whether a published port is free or a bind source exists. Failures come first, each with what to fix. A failed check disables **Deploy**, and Dill declines at apply anyway; an unknown result only warns. An agent that does not report checks shows **not checked**. The API returns the checks of a declined run, and a Git auto-deploy or webhook that Dill declines for one records `check_failed` and is not retried.

### Going back to an earlier version

On a stack's history, **Go back to this version** deploys an earlier successful deploy again: the files the host kept of it, run with the image IDs its containers had. Nothing is pulled, and it is reviewed like any deploy, with rollback on by default where the agent supports it. It restores containers and configuration, **not data**; variables and secrets are the current ones (the review names the variables that changed since), and hook jobs run again. The workspace or Git source is not changed, so the stack page says which version runs and whether the source differs. A Git stack with auto-deploy would deploy the new version again on its next change; the review offers to pause it.

It is offered only when Brine has the deploy's image IDs, the host still has its files, the engine is the same and the agent can run recorded images. Otherwise the history says what is missing, and if the host no longer has an image, Dill's refusal is shown.

The agent keeps the images a deploy replaces, tagged under `localhost/dill-kept/`: two per service by default, set with `--keep-images` on `brine agent` (paired hosts) or on the Brine server (this machine); `0` keeps none. The image each saved snapshot was taken with is kept too, under `localhost/dill-snapshot/`, whatever `--keep-images` says, until the snapshot expires or its save fails. The Images pages mark them **Kept for going back** or **Kept for a snapshot** and offer no Remove; `DELETE /api/images/{id}` refuses one unless it carries `kept=true`.

Over the API, `POST /api/stacks/{name}/goback` takes `{"request":"…"}`, the request ID an earlier deploy answered with, with the same role as a deploy. It plans and applies in one call, rolls back if it fails where the agent can, and pauses Git auto-deploy first unless the body has `"pause_auto_deploy": false`. The answer names the variables that changed since that deploy, without values.

### Rollback and recovery

A deploy or update review has **Put the old containers back if this fails**, on by default when the host's agent supports it. A failed or cancelled run whose containers are back says so, is never shown as a success and does not advance the deployed revision. **Data is not restored.** An update that was killed part way leaves containers set aside; the stack page and Attention then offer **Recover**, keeping either the previous or the current containers. See [docs/hosts.md](docs/hosts.md#rollback-and-recovery).

Over the API, `POST /api/stacks/{name}/up` and `/update/pull` take `"rollback": true` and `"remove_snapshots": true` ([delete expired snapshots](docs/snapshots.md#deleting-expired-snapshots)), both off when omitted, and `POST /api/stacks/{name}/recover` takes `{"choice":"previous"}` or `{"choice":"current"}`, with the same role as a deploy.

Git auto-deploy, incoming triggers and schedules follow each stack's **Put the old containers back if an automatic deploy fails** setting, which the owner can also set with `PUT /api/stacks/{name}/auto-rollback` and `{"auto_rollback":true}`. It is on for new stacks and off for existing ones. When it is on and the host or Dill cannot roll back, nothing is deployed. See [docs/hosts.md](docs/hosts.md#automatic-deploys).

## Configuration variables

For local stacks, use **More → Variables** for values common to
stacks. Each stack page shows inherited values and lets you add stack-specific
values. Stack values win over shared values with the same name. These are **non-secret configuration**:
values are stored on disk and can appear in Pkl output, plans, diagnostics, and
container inspection. Do not store credentials or other sensitive values here.

Names are uppercase letters, digits, and underscores, beginning with a letter.
Enter the short name `APP_DOMAIN` in the UI, and read the namespaced value in Pkl:

```pkl
local domain = read("env:BRINE_VAR_APP_DOMAIN")
local logLevel = read?("env:BRINE_VAR_LOG_LEVEL") ?? "info"
// Example use: ["PUBLIC_URL"] = "https://\(domain)"
```

Legacy invocations receive variables only in the stack-scoped Dill process, not
Brine's own environment.
a later variable change invalidates the reviewed inputs. Secret references in
Variables are separate from these configuration values and never become
`BRINE_VAR_` secret material. Saving
or deleting a variable does not redeploy: the next operation uses the current
values. A change between plan and deploy can change the outcome; re-plan after
any variable change. Global variables are visible to every legacy stack; they are
not an isolation or authorization mechanism. Back up the private Brine data
directory if these settings must be retained. One Brine process must own a data
directory; cross-process variable writes are not coordinated.

For operator-managed backups of private Brine state and an isolated restore drill, see [Control-plane backup and recovery](docs/control-plane-recovery.md). This does not cover application data.

## Requirements

- Go 1.26+ to build from source
- Node.js 22+ and npm to build the web assets (`make build` does this for you)
- Nothing else for deploying: stacks on this machine deploy through Brine's own
  agent, which uses the Dill library built into Brine. Deploying needs
  a local Unix engine socket (`unix://…`); with another engine address the agent
  only reads, and Brine logs why. The image also bundles the `dill` program, for
  a person to run by hand.
- Pkl (Dill can download it with checksum verification, or set `DILL_PKL_PATH`)
- Docker or Podman with an accessible socket
- `git` for Git-backed stacks

## Quick start

```sh
make build
./bin/brine
```

On first start Brine generates an admin password and API token and writes them
to `~/.brine/credentials.json` (mode `0600`); they are not printed to logs:

```sh
cat ~/.brine/credentials.json
```

**Optional member email recovery:** With file-managed owner credentials, configure `BRINE_RECOVERY_SMTP_ADDR` (implicit TLS host:port) and `BRINE_RECOVERY_SMTP_FROM` at startup. If required, inject `BRINE_RECOVERY_SMTP_USER` and `BRINE_RECOVERY_SMTP_PASSWORD` privately. TLS verifies the relay against system roots, or exclusively against `BRINE_RECOVERY_SMTP_CA_PEM` if set. Do not put relay credentials in project source. Members enroll on **My stacks** using their current password and confirm a code delivered to their mailbox. The **Forgot your member password?** link on the sign-in page submits a request without revealing membership. Codes expire in ten minutes and can only be used once. Repeated requests do not replace a current code. A lost mail acknowledgement is not proof that delivery failed. After reset, sign in normally; old sessions are invalid. This does not reset the owner or grant access to another stack. If a verified mailbox is lost, the owner can remove and re-invite the member under a new identity. Protect recovery mailboxes and use HTTPS for Brine.

**Forgot the file-backed owner's password?** Stop every Brine process using that data directory first: a running process caches the old password and sessions. The reset refuses while one holds the directory's lock. As the service account, supply a new password (at least 15 characters) from a private password-manager pipe or mode-0600 input file, not a command-line argument. For example, `brine --reset-owner-password --data-dir /absolute/path/to/brine-data < /private/path/new-password`. Use a single line; stdin is never echoed and the command prints no credentials. It only replaces the password in an existing, complete credential file: it does not create accounts, rotate the API token or start a server. Restart normally and verify the new login. If directory sync fails after publication, inspect state before retrying. If the service uses `BRINE_AUTH_PASSWORD` or `--auth-password`, change the password in the deployment configuration instead; the file is not authoritative in that case.

Open <http://localhost:8080> and sign in. To set credentials explicitly:

```sh
BRINE_AUTH_PASSWORD='choose-something' ./bin/brine
```

## Docker

Tagged builds are published to `ghcr.io/umayr/brine` for Linux amd64 and
arm64. Use the tag or digest from the [GitHub release](https://github.com/umayr/brine/releases)
rather than a floating `latest` tag. Paired hosts run the agent from the same
image, so a new Brine image updates them too; see [hosts](docs/hosts.md).

The image bundles Brine, Dill of the same version, and Pkl (0.31.1). **Down** removes the stack's containers and keeps its network, which the record lists as kept, not as a failure. **Teardown** also attempts image removal and keeps existing networks and named volumes. Inspect the target before retrying; see the [cleanup recovery runbook](docs/control-plane-recovery.md#if-down-or-teardown-fails).

```sh
docker build -t brine .
docker run -d --name brine --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v brine-data:/data \
  -e BRINE_AUTH_PASSWORD='choose-something' \
  brine --bind 0.0.0.0
```

The container must bind its internal interface; publish only to host loopback.
`--stop-timeout 200` gives Brine time to finish deploys its own agent is running
when it stops (it waits up to 3 minutes); in Compose use `stop_grace_period: 200s`.
Read generated credentials from the private data volume, not container logs.
The image's health check (`brine healthcheck`) asks `/api/health` at the address
Brine wrote to `BRINE_HEALTHCHECK_ADDRESS_FILE` when it started listening, so it
follows `--port` and `--bind`. The file is in `/tmp`: with `--read-only`, give the
container a writable `/tmp` (`--tmpfs /tmp`), or it reports unhealthy while Brine
serves. Podman runs it only from a Docker-format image; an OCI-format image has no
health check.

For Podman, mount its socket and override the engine flags:

```sh
docker run -d --name brine --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /run/user/1000/podman/podman.sock:/run/podman/podman.sock \
  -v brine-data:/data \
  -e BRINE_AUTH_PASSWORD='choose-something' \
  brine --bind 0.0.0.0 --engine podman --engine-socket unix:///run/podman/podman.sock
```

Build args: `PKL_VERSION` (default `0.31.1`; the download must match the digest
in `dill/internal/loader/pkl-toolchain.json`), `VERSION` (the version string of
both programs).

To connect other hosts with their own agent, see [connecting other hosts](docs/hosts.md).

The container runs as root because it needs the Docker socket. Treat access to the
socket as root access to the host.

## systemd

```sh
sudo useradd --system --home /var/lib/brine --shell /usr/sbin/nologin brine
sudo usermod -aG docker brine

sudo install -m 0755 bin/brine /usr/local/bin/brine
sudo install -m 0755 bin/dill  /usr/local/bin/dill
sudo install -m 0755 /path/to/pkl  /usr/local/bin/pkl

sudo install -m 0644 packaging/brine.service /etc/systemd/system/brine.service
sudo install -d -m 0750 /etc/brine
sudo install -m 0600 packaging/brine.env.example /etc/brine/brine.env
sudo editor /etc/brine/brine.env   # set BRINE_AUTH_PASSWORD

sudo systemctl daemon-reload
sudo systemctl enable --now brine
sudo systemctl status brine
```

`StateDirectory=brine` creates `/var/lib/brine` with the right ownership. If you use
Podman instead, adjust `User`, `Group`, `ExecStart`, and the socket in the unit.

## Authentication

- Browser sessions use an `HttpOnly`, `SameSite=Lax` cookie. State-changing requests
  require a CSRF token (the UI adds it automatically).
- API clients use `Authorization: Bearer <api-token>` and do not need CSRF.
- **Settings → General → Members** is available to the file-managed owner. Invite a username, choose a role and assign stack names. Send the one-time invitation code privately; the member visits `/accept-invitation`, enters the code and sets a password, then signs in normally. Invitations expire after 24 hours. A viewer can read container inventory for assigned stacks; an operator can also start, stop or restart those named stacks using the existing CSRF-protected lifecycle API. An admin can use the same operations across stacks and list stack inventory. Member sessions are not owner sessions: settings, secret management, source changes, global container APIs and deploy/teardown are not granted. The member landing page lists assigned stacks; it is not the owner dashboard. **Remove** cancels a pending invitation or denies future member requests, including existing sessions. If a lifecycle request is in progress, removal returns a conflict without changing access. Retry after that request finishes; removal does not undo prior operations. To change grants, remove and re-invite; the new identity cannot revive the previous session. Back up the private `members.json` as credential state. Member email recovery is disabled unless a recovery relay is configured (see below).
- Prefer **Settings → General → Scoped API keys** for inventory scripts on installations with a file-managed owner. Confirm the owner password, choose **List stacks** and/or **List recipes**, and set a lifetime of 1–90 days. Copy the new bearer once. **List unexpired keys** shows key IDs, scopes and expiry without asserting that a member-bound key currently has access. **Revoke** rejects future requests immediately. For a **member-bound** key, open **Settings → General → Members → List members**. For an active member, select an assigned stack (enter a stack name for an admin), choose **Issue one-day inventory key**, and confirm your password. Copy the bearer from **Scoped API keys**, then dismiss it. The key list shows its member ID, stack and expiry; revoke it there. To choose another lifetime, the authenticated settings POST accepts `action: "create_key"`, `scopes: ["containers:list"]`, `subject: {"member_id": "<stable member ID>", "stack": "media"}`, `ttl_days`, and the current owner password with normal CSRF protection. It permits only `GET /api/stacks/media/containers` and rechecks the active member’s current stack access on every request. It does not list stacks, recipes or other members. Removing the member denies future use; disabling a key permanently requires revoking the key (a temporary loss of stack assignment is not permanent revocation). Members cannot issue keys through this owner endpoint. The two owner inventory permissions cover instance-wide inventory (`GET /api/stacks` and `GET /api/recipes` respectively), not individual details, file reads or mutations. Up to 64 active keys are supported. Keep `api-keys.json` private alongside `credentials.json`; it stores hashes, not bearer values. Losing it denies scoped access; restoring old auth state can undo revocations, so revoke or rotate credentials after restoring a backup. Owner credential changes invalidate existing scoped keys. These keys are unavailable with deployment-supplied credentials or `--no-auth`. A third permission, **Read Prometheus metrics**, opens only `GET /metrics`, and is the only one whose key may have no end date: see [docs/metrics.md](docs/metrics.md).
- The unrestricted legacy API token is in `credentials.json`:

  ```sh
  TOKEN=$(jq -r .api_token ~/.brine/credentials.json)
  curl -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/stacks
  ```

- Member grants do not grant owner access. Only the owner can administer credentials, members and scoped keys.
- In **Settings → General**, update the username and password, or show, copy, and
  regenerate the API token. Each action asks for your current password in a
  confirmation dialog. New passwords must have at least 15 characters. A
  sign-in change signs out all browser sessions and
  leaves the API token alone; regeneration immediately invalidates the old
  token and does not sign out browsers. Changes take effect without a restart.
- Flags and environment settings take precedence and lock their individual
  fields in General. An externally configured token is never shown in the app.
  When both password and token are supplied at startup, no credentials file is
  opened and the account is managed entirely outside the app. Without a
  username override, Brine uses the stored username, or `admin` if none exists.
- Run only one Brine process per data directory. Brine holds `brine.lock` in it
  for as long as it runs, and a second Brine started on the same directory
  refuses with "the data folder is in use by another Brine (pid …)". So do
  the offline commands: `--reset-owner-password`, `--process-quarantine
  recover`, `--init-webhooks` and `--init-source-history`. Brine v0.15.0 and
  older take no lock and cannot be detected: stop them before starting this
  release. If you edit or replace the
  credentials file outside Brine, restart Brine with the verified file before
  using General. If an update reports uncertain durability, inspect the private
  file before restarting; Brine refuses further changes until restart.
- Sessions live in memory; restarting Brine signs everyone out.
- Login and General's password confirmations share a 20-attempt budget per
  client IP in a fixed five-minute window, including successful attempts.
  Success does not reset the window. Limits are per process
  and reset on restart. Password checks are globally bounded; overload can return
  HTTP 503. Brine uses the direct peer address and does not trust forwarded IP
  headers. Behind a reverse proxy, all clients sharing its address share one login
  budget and can lock each other out; restrict access at the proxy and apply
  appropriate per-client rate limits there. Multiple Brine instances do not share
  limits, so distributed clients and requests spread across instances can multiply
  the aggregate attempt rate. If the 10,000-address table is full of live entries,
  new addresses are rejected until an entry expires; live limits are never evicted
  to admit a newcomer. Expired slots are reclaimed on demand. A distributed
  flood can therefore deny login to new addresses for as long as the table stays
  full; enforce network-level abuse controls at the proxy or other network boundary.
- Brine does not terminate TLS. Put it behind a reverse proxy and add
  `--secure-cookies` to the `ExecStart` line.

`--no-auth` disables authentication and CSRF. Use it only on localhost during
development; it is explicitly unsafe on a network. Never publish or proxy a
no-auth instance, including through a reverse proxy bound to a LAN interface.
Loopback binding and browser-origin checks are defense in depth, not authentication;
local processes and non-browser clients can still control it.

## Configuration

| Flag | Environment | Default | Description |
|---|---|---|---|
| `--port` | | `8080` | HTTP listen port |
| `--bind` | | `127.0.0.1` | Literal listen IP; no-auth requires loopback |
| `--data-dir` | | `~/.brine` | Stack files, recipes, credentials |
| `--engine` | | `docker` | `docker` or `podman` |
| `--engine-socket` | | auto | Engine host/socket, e.g. `unix:///var/run/docker.sock` |
| `--dill` | | unset | Ignored, and removed in a later release: stacks on this machine deploy through Brine's own agent |
| `--staging-socket` | | unset | Opt-in absolute local dill-serve Unix socket; requires `--staging-identity` and authentication |
| `--staging-identity` | | unset | Stable operator-asserted local staging target identifier; not receiver attestation |
| `--remote-registry-dir` | | unset | The HTTPS targets an earlier release paired: read only to list them for re-pairing; see [old HTTPS targets](docs/hosts.md#old-https-targets) |
| `--auth-user` | `BRINE_AUTH_USER` | stored or `admin` | Admin username |
| `--auth-password` | `BRINE_AUTH_PASSWORD` | generated | Admin password |
| `--api-token` | `BRINE_API_TOKEN` | generated | Bearer token for API clients |
| `--no-auth` | | `false` | Disable auth (development only) |
| `--secure-cookies` | | `false` | Set `Secure` on the session cookie |
| `--session-ttl` | | `12h` | Session lifetime |
| `--request-timeout` | | `30s` | Timeout for ordinary HTTP handlers |
| `--deploy-timeout` | | `30m` | Timeout for deploy/teardown/git commands |
| `--dev` | | `false` | Re-parse templates on every request |
| `--secret-providers` | | off | Absolute private owner-only policy file of Vault KV v2, Infisical and allowlisted file connections for managed secrets; needs authentication. Replaces `--broker-policy`, which is refused; see [secrets](docs/secrets.md) |
| `--audit-dir` / `--audit-max-bytes` | | `<data-dir>/audit` / 4 MiB | Audit log location and size limit (64 KiB to 32 MiB); [Audit log](docs/audit-log.md) |
| `--host-helper-socket` | | off | Socket of the [host helper](docs/host-helper.md), so that a service's snapshot block can run a script listed on this host |
| `--source-history-dir` / `--source-history-key` | | off | Existing private source archive and external key; [Linux setup](docs/source-history.md) |
| `--source-history-max-objects` / `--source-history-max-bytes` | | 100 objects / 256 MiB | Restart-time source archive write limits shared across stacks; existing revisions stay readable after lowering |
| `--metrics-history-enabled` | | `false` | Record this machine's and every connected host's CPU, memory, disk and load once a minute, for the 1 h, 24 h and 7 d charts on each host page; see [Metrics history](#metrics-history). Read at startup |
| `--metrics-history-dir` / `--metrics-history-max-pages` | | data folder / no limit | An existing folder of its own for `metrics-history.db`, and a size limit in 4 KiB pages; recording stops at the limit, nothing is deleted |
| `--backup-dir` / `--backup-interval` / `--backup-keep` | | off / manual / required | [Snapshots of Brine's own state](docs/control-plane-recovery.md); `POST /api/backup` or Settings → Backup takes one |
| `--restore-drill` / `--restore-drill-dir` | | | Restore a snapshot into an empty directory, load it, report and exit |
| `--init-source-history` | | `false` | Initialize that empty archive explicitly and exit |
| `--version` | | | Print the version |

## Remote hosts

Other hosts pair with Brine's agent from **Hosts**; see [hosts](docs/hosts.md).
HTTPS targets were removed: Brine lists the ones an earlier release paired for
re-pairing, and does not start while one of their requests has no verified
outcome; see [old HTTPS targets](docs/hosts.md#old-https-targets). The SSH
remote path and the audited environment reveal were removed earlier;
`--remote-forward-dir`, `--remote-reveal-enabled`, `--remote-reveal-seed-path`
and `--remote-reveal-audit-dir` fail at startup with a message saying so.

## Local snapshot staging

With both staging flags configured, an authenticated browser session can prepare a
complete immutable project snapshot review, then separately confirm a one-shot
transfer to the local Unix socket. The receiver must advertise the provisional
snapshot-staging capability and match the selected stack and engine. Unix socket
access control is the trust boundary; the asserted identity does not attest the
receiver. Remote staging is unsupported.

Snapshots may contain sensitive files, including ignored files and keys; the file
list is not a secret scanner. Only transfer occurs, never evaluation or deployment.
Existing secret and downgrade guards remain mandatory for any later operation.
Reviews show the captured source root and are held in memory for up to five
minutes, bounded to eight reviews and 64 MiB, and invalidated by restart.
In-app variable writes are serialized with final consent and transfer. The source
root is not a filesystem sandbox: external writers and trusted ancestors remain
outside that coordination. Variable and session lease waits are cancellable.
Staging admission is limited to eight requests: the shared legacy stack lock
itself cannot be interrupted, so a cancelled waiter may remain until that lock is
released, but is checked before further work. Logout prevents a confirmation that
has not acquired its submission lease; that lease may be acquired just before the
physical POST, and once it wins, logout waits for the network operation and cannot
recall an already-started upload. Shutdown cancels staging requests and closes
the review store. It is serialized with the submission decision: shutdown winning
first prevents a POST, including during receiver negotiation; if submission wins,
cancellation cannot recall an already-started POST and its outcome may be unknown.
If transfer outcome is unknown, do not retry: inspect the receiver before
preparing another review.

## Trust boundary

Engine socket access grants host-level control. Keep authentication and CSRF enabled. Dill and Pkl run with the server user's filesystem permissions. Do not put credentials in project files or logs. [docs/security.md](docs/security.md) covers who may use each route, how paired hosts are trusted, what a backup holds and how to recover credentials.

## Data directory

Persisted credentials require a canonical, service-owned mode-0700 state directory
and a regular, service-owned, single-link mode-0600 credential file. Symlinks,
group/world-writable ancestors (including sticky temporary directories), and ACLs
that expand or inherit access are rejected rather than silently repaired. macOS
permits deny-only ACLs; Linux rejects extended access and default POSIX ACLs.
Provision a private state directory without inherited grants before startup; mode
bits alone do not neutralize ACLs. Uninspectable ACLs fail closed. File-backed
credential handling is supported on Linux/macOS; other platforms require explicit
credentials instead of an insecure filesystem fallback.

```
~/.brine/
  brine.lock                # 0600, held while Brine runs; holds its pid
  credentials.json          # 0600
  metrics-history.db        # 0600, with --metrics-history-enabled
  stacks/<name>/
    compose.pkl             # entrypoint (configurable)
    meta.json               # stack metadata, git status
    repo/                   # clone for git-backed stacks
  recipes/<slug>/
    body.pkl
    meta.json
```

Stack and recipe paths are validated; newly created directories are `0700` and files `0600`.

### Metrics history

Off by default. With `--metrics-history-enabled`, Brine holds one metrics stream to its own agent and one to each connected paired host that offers metrics, and records a sample a minute into `metrics-history.db` (SQLite) in the data folder, or in `--metrics-history-dir`. Each host page, **This machine** included, then has 1 h, 24 h and 7 d charts beside Live. A step with nothing recorded (Brine stopped, the host disconnected, history off) reads "not recorded", never zero. Samples come about a minute apart rather than on the minute, so a 1 h step that falls between two samples less than 90 seconds apart reads as the step beside it: a gap shows only where a sample is missing. Live metrics work the same with history on or off.

- **Size.** A week of one host is about 0.85 MB. Settings → Metrics History shows the file and its size.
- **Clearing.** Brine never deletes history on its own, not even to make room. An owner clears it by hand: Settings → Metrics History → Clear History reviews the samples older than 7 days, 30 days, 90 days, 180 days or 1 year, for one host or all hosts (including hosts no longer paired), with their time range, count and the file's size, and deletes only the reviewed rows after confirmation. The API is `GET /api/metrics-history/clear?host=&older_than_days=` to preview and `POST /api/metrics-history/clear` with `{"host": "", "older_than_days": 90}` to clear (`host` empty means all hosts). Each clear is audited with its scope and count. The file does not shrink; SQLite reuses the freed space for new samples. If the disk fills, `--metrics-history-max-pages` is reached or a write fails, recording stops for the rest of the run, and the host pages and Settings say why. Turning history off keeps the file.
- **Pairings.** Samples are kept by pairing: a host that is revoked and paired again starts a new history, and its old samples are kept but not shown. Brine's own machine is `local`, which no pairing can be.
- **Backups.** The file is copied consistently while Brine records. In the data folder it is also copied when a later run has history off; a file in a custom `--metrics-history-dir` is not backed up once history is off.
- **Restart only.** Turning history on or off, or moving the file, takes effect at the next start.

On first open of an absent recipe library, Brine stages starter recipes privately and publishes them together without replacing an existing library. Existing empty or partial libraries are not repaired, and deleted starters are not restored. Existing recipe directories are left unchanged, including their permissions; unlike earlier versions, startup no longer chmods them. Check their permissions independently; the data directory is still restricted to `0700`. A non-directory or symlink at the library path fails startup.

A seed or publication error stops startup; restart retries if the library remains absent. Failed publication retains the private `.recipes-attempt-*` directory for inspection; inspect the library before retrying if publication was uncertain. Cleanup after success or a known pre-publication failure is best effort and may leave an attempt directory. Atomic publication requires Linux or macOS; on other platforms where Brine builds, an existing library remains usable, but creation fails closed.

Git stack creation uses the configured deploy timeout (five minutes when it is
non-positive), rather than the ordinary request timeout. A request cancellation
or deadline before publication stops registration and cleans that attempt's staging
area; existing stack paths are never replaced. Once publication begins, cancellation
cannot guarantee rollback. If the response is lost, check the stack name before
retrying: creation may have succeeded. A process crash can leave a private staging
directory requiring operator inspection. Git retains the service's existing
execution environment and authority.

File-backed authentication requires a canonical private data directory on Linux
or macOS: owned by the server user, mode `0700`, beneath root/server-owned
ancestors without group/other write permission. Credential files must be regular,
single-link, server-owned files with mode `0600`; symlinks, hardlinks, unsafe
parents (including temporary shared directories) and permissive existing state
are rejected before credentials are read. Brine does not chmod unrelated files
or automatically repair preexisting unsafe state. Before upgrading an existing
installation, stop Brine and inspect the exact data directory and credential
file ownership, modes and link identities; deliberately provision a private
canonical location rather than blindly chmodding a path that may be a link.
New image data volumes start private; existing volumes retain their old modes
and may require operator repair. On other platforms, supply both explicit login
password and API token; file-backed credential loading fails closed.

## Stacks

Stacks amend the published Dill schema:

```pkl
amends "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl"

config {
  name = "my-app"
  engine = "docker"
  services {
    ["web"] {
      image = "nginx:alpine"
      ports {
        new Port { target = 80; published = 8080 }
      }
    }
  }
}
```

Keep `config.name` equal to the Brine stack name. The starter template syncs it while
you type, and the server rewrites the placeholder on create if it was left as `my-app`.

### Drift

For the owner, a stack's status line says whether it still runs what Brine last deployed. Brine asks the
stack's host, its own agent included, for Dill's plan of the last successful deploy: the same request and
the files it used, which the host keeps. Nothing is uploaded, written or saved, and no secret file is
delivered. Brine never compares the running containers itself.

- **matches the last deploy:** the plan changes nothing. Kept resources and images pulled on every deploy do
  not count.
- **changed outside Brine:** the plan would change something; the line names each resource, the change and the
  fields, never their values.
- **drift unknown:** the host could not be reached, refused or failed the check. The reason, and for a coded
  refusal what to fix, is shown.
- **not compared:** the last deploy cannot be planned again: its variables changed (their values are not kept),
  the host's engine changed, or its files are no longer on the host. It is also not compared while a request on
  the stack is being planned, applied or has no final answer, and after a stop through Brine.
- **source changed since the last deploy:** the files, entrypoint or variables a deploy would send now differ
  from the last deploy's, by digest.

Nothing is compared before the first successful deploy, while a deploy runs, or after one whose outcome is
unknown. The check runs when the page opens, again under the Live Updates preference but no more often than
every 30 seconds (each one is a plan on the host), and with **Check again**. Results are reused for 20 seconds,
unless a request on the stack was sent since.

### Upgrading existing stacks to Dill 0.20

Dill 0.19 moved to a strictly typed schema with object forms only, and 0.20
constrains every identifier field. Before running
existing stacks with the new binary, point their import at
`package://pkg.ushd.ca/dill@0.32.0#/dill.pkl` and rewrite:

- `ports = List("8080:80")` → `ports { new Port { target = 80; published = 8080 } }`
  (`protocol` and `hostIp` are fields of `Port`).
- Service `volumes = List(...)` → `mounts { ... }`. Named volumes become
  `new VolumeMount { volume = "pgdata"; target = "/var/lib/postgresql/data" }` and
  must be declared in `config { volumes { ["pgdata"] {} } }`. Binds become
  `new BindMount { source = "/abs" or "./rel"; target = "/x"; readOnly = true }`
  and tmpfs `new TmpfsMount { target = "/tmp" }`. `Mount`, `externalVolume` and the
  mount `name` are gone: declare external volumes as
  `volumes { ["x"] { ownership = "external"; name = "engine-name" } }`.
- `dependsOn = List("db")` → `dependsOn { new Dependency { service = "db" } }`
  (default condition `"ready"`).
- Health check `test` → `new ExecTest { argv { "pg_isready" } }`,
  `new ShellTest { script = "..." }` or `new NoTest {}`.
- `networkMode` accepts only `"bridge"`, `"host"` or `"none"`; use `networks`
  for named networks.
- Hooks `beforeCreate`, `afterCreate`, `beforeUpdate` and `afterUpdate` are removed:
  use `beforeUp` / `afterUp` (`UpHook`, with `onChange`) and `beforeDown` /
  `afterDown` (`DownHook`).
- A Plan marks a hook whose job is manual (Dill v0.23.0 reports `manual: true`) as
  a manual hook: the deployment does not run it and needs an earlier successful
  run, from **Run job** on the stack page or `dill job`.
- Resource fields are typed: `memLimit = 512.mib`, `cpus = 0.5`,
  `cpuset { 0; new CpuRange { first = 2; last = 5 } }`, `capAdd { "NET_ADMIN" }`,
  `devices { new Device { hostPath = "/dev/dri" } }`, `pidsLimit` of -1 or above 0,
  and `cpuShares` from 2 to 262144. Dangerous capabilities need
  `--allow-privileged`, like `privileged`.
- From 0.20: omit `name`, `command` or `entrypoint` instead of setting `""` or
  `List()`; `containerName` and volume `name` need at least 2 characters;
  `image` and `user` can't contain whitespace (`user` is `name|uid[:group|gid]`);
  environment keys can't contain `=`. `TmpfsMount` defaults to `noexec`,
  `nosuid` and `nodev`; set `noexec = false` where a program runs from tmpfs.
  New typed fields: `readOnlyRootFilesystem`, `groupAdd`, `platform`,
  `workingDir`, `extraHosts` and `logging`.
- From 0.21 (no breaking changes): `capDrop`, `noNewPrivileges`, `pidMode = "host"`
  (needs `--allow-privileged`), `hostname`, and `propagation` on `BindMount`.
- From 0.22 (no breaking schema changes): `restartRetries` (with
  `restart = "on-failure"`), `stopSignal`, `stopGracePeriod`, `ulimits`, `sysctls`,
  `tty`, `stdinOpen`, `shmSize`, `dns`, `dnsSearch` and `dnsOptions`. `stop` and
  `down` now use the container's grace period instead of a fixed 10s, and plan
  diffs never show environment values.
- From 0.23 (no breaking schema changes): `trigger`, `timeout`, `successExitCodes`
  and `attempts` on `Job`. Dill keeps each job's last container as its outcome;
  one left behind by an older Dill needs `dill job NAME --retry`.

Brine does not rewrite existing stack files, recipes, or Git repositories.
Validate the migrated project and review its plan before deploying. These Pkl
schema changes do not rename Brine's own REST API fields or Git settings.

Git-backed stacks support branch, subfolder, entrypoint, and read-only settings.
A repository is reached over `https`, `ssh` or a local path; other Git transports
(`http`, `git`, `ext::`) are refused. A user or password in the URL is kept for
Git and shown nowhere.
Git auto-deploy pulls on the stack's poll interval and deploys each new commit
once, unattended, like a webhook's deploy, for stacks that deploy through an
agent: a host stack, or a local one, which deploys through Brine's own agent.
If Brine's own agent did not start, local auto-deploy stays paused: the
preference and interval are saved, and you pull, review and deploy manually. See
[docs/hosts.md](docs/hosts.md#git-auto-deploy). Remote HTTPS Git policy is
separate.

## API

All routes are under `/api` and require authentication (except `/api/health`).

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/health` | Liveness check (public) |
| `GET/POST` | `/api/stacks` | List or create stacks |
| `POST` | `/api/stacks/git` | Create a stack from a Git repository |
| `GET/PUT/DELETE` | `/api/stacks/{name}` | Read, update, or delete a stack |
| `POST` | `/api/stacks/{name}/{up,down,stop,start,restart,teardown}` | Lifecycle |
| `POST` | `/api/stacks/{name}/update/pull` | Pull an update's images and return the plan to review |
| `GET/POST` | `/api/stacks/{name}/snapshots`, `/restore-data` | List [saved data](docs/hosts.md#saved-data) and restore one snapshot |
| `POST` | `/api/stacks/{name}/update` | Apply that plan: `{"request":"<request_id>"}` |
| `POST` | `/api/stacks/{name}/recover` | Settle an interrupted update: `{"choice":"previous"}` or `"current"` |
| `POST` | `/api/stacks/{name}/job` | Run one job: `{"job":"name","retry_job":false}` ([docs/hosts.md](docs/hosts.md)) |
| `GET` | `/api/stacks/{name}/plan` | Desired-vs-live plan |
| `GET` | `/api/stacks/{name}/validate` | Validate the entrypoint |
| `GET` | `/api/stacks/{name}/containers` | Containers by `dill.stack` label |
| `GET/POST` | `/api/stacks/{name}/files` | List or create stack files |
| `GET/PUT/DELETE` | `/api/stacks/{name}/files/{filename}` | Read, write, or delete a file |
| `POST` | `/api/stacks/{name}/entrypoint` | Change the entrypoint |
| `GET/PATCH` | `/api/stacks/{name}/git` | Git settings |
| `POST` | `/api/stacks/{name}/git/pull` | Pull |
| `POST` | `/api/stacks/{name}/git/push` | Commit and push (non-read-only); optional `{"message":"…"}` |
| `GET` | `/api/containers` | All engine containers |
| `GET` | `/api/containers/{id}` | Inspect |
| `POST` | `/api/containers/{id}/{start,stop,restart}` | Control |
| `GET` | `/api/containers/{id}/logs` | SSE log stream |
| `GET` | `/api/images` | List images |
| `POST` | `/api/images/pull` | Pull (SSE progress) |
| `DELETE` | `/api/images/{id}` | Remove |
| `GET/POST` | `/api/recipes` | List or create building blocks |
| `GET/PUT/PATCH/DELETE` | `/api/recipes/{slug}` | Manage a building block |

Git push uses `chore: update stack via brine` for an omitted, whitespace-only, or empty object body, or an empty `message`. Otherwise the body must contain exactly one string `message` and fit within 64 KiB. Invalid bodies return `400` before Git runs on an otherwise eligible stack.

The container and image routes act on Brine's own host. Add `?host=<id>`, a paired host's ID from **Hosts**, to act on that host instead; without it the answers are unchanged. Only the owner may name a host, with a browser session or the owner API token. Members and scoped keys are refused (`403`), and an unknown host is `404`.
- **Reads** wait at most 5 s. A host that doesn't answer in time is `504`, a disconnected one `503`, and an engine that isn't answering `502`.
- **Changes** go only to a connected host whose agent has deploy access. A read-only host, or one whose access is unknown, is refused with `403`, and a disconnected one with `503`, with nothing sent. The agent's answer decides in the end.
- A Dill-managed container gets only `POST …/stop?host=<id>&emergency=true`; start, restart and a plain stop are `409`. A change whose result Brine can't confirm is `202` with `"status":"unknown"`. Check the host before retrying; Brine never retries it.
- Registry credentials go only to the paired host's agent, for that one pull, and are never stored or sent to another host. Changes are recorded in the audit log with the host and object, as on the pages.

`POST /api/containers/{id}/stop?emergency=true` stops a Dill-managed container directly, bypassing Dill, and `DELETE /api/images/{id}?force=true` removes an image even when containers use it (a paired host's agent on Podman refuses that). Both work on this machine and with `?host=`. Only the owner reaches them, by browser session or the owner API token, which is the owner's full credential for automation; members and scoped keys are refused before the route runs. Each is audited with the actor, `bearer` or `cookie`, the host and the option (`emergency`, `force`). Who may use each route, and which need a browser session, is in [docs/security.md](docs/security.md).

For local stacks, deleting a stack accepts `{"remove_containers": true}` to take the stack down first; an omitted or empty body does not remove containers. The down goes through Brine's own agent, and an optional `"confirm":"exact-stack-name"` lets it run by the stack's labels when its project cannot be used; the answer is then `200` with `{"deleted":…,"containers":"stopped by labels, recipe unreadable"}` instead of `204`. **Teardown** requires `{"confirm":"exact-stack-name"}` matching the URL's stack name. Missing or mismatched confirmation returns `409` without starting Dill. Invalid bodies (including unknown or duplicate keys) return `400` without changing the stack.

## Development

```sh
make run          # build web assets + binary, run with --dev
make test
make test-race
make vet

# Standalone component contracts (no engine or Dill required)
npm ci
npm run build:web
npm run test:components
```

### Browser regression harness

The tracked fixture and Playwright suite provide browser regression checks locally
and in CI. Install dependencies with `npm ci` first.

```sh
npx playwright install chromium
npm run test:ui
```

To use an existing Chromium-compatible browser instead, set
`PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` to its executable before running the UI tests.
The suite runs source/component contracts and browser checks against automatically
managed disposable fixtures on localhost ports 18082 to 18273 (18082 is the main
fixture, 18083 tests synthetic sign-in). These ports must be free; existing servers
are not reused. To run a second copy of the suite at the same time, for example
from another checkout, give it another base: every port is
`BRINE_TEST_PORT_BASE` (default 18000) plus a fixed offset, so
`BRINE_TEST_PORT_BASE=28000 npm run test:ui` uses 28082 to 28273.
The managed fixtures never use a real Dill or engine. Screenshots are saved
under `test-results/`; these checks do not run lifecycle actions.

To include the production credential flow, set `BRINE_CREDENTIAL_FIXTURE_DIR`
to a disposable private directory with the ancestry required by
[file-backed auth](#data-directory). The test uses a unique child directory and
localhost port 18085 (offset 85 from the base), without a real engine or Dill.

 To use a separately
started disposable login instance, set `BRINE_VISUAL_BASE_URL` and
`BRINE_VISUAL_PASSWORD` before running `tests/visual.spec.js`.

For populated UI testing without Docker or Dill, start the read-only fixture
server from the repository root:

```sh
go run ./cmd/brine-fixture  # http://127.0.0.1:18082
# In another terminal:
BRINE_FIXTURE_BASE_URL=http://127.0.0.1:18082 npx playwright test tests/fixtures.spec.js
```

The fixture uses temporary data, binds only to localhost, blocks infrastructure
writes, and never connects to a real engine. Its optional `--auth` mode permits
only login/logout POSTs using disposable fixture credentials. It provides example
stacks, containers, images, and logs. It is intended for visual inspection, not
lifecycle integration tests. The ignored `.local/` directory is not a production runtime dependency.

### Development file reload

Run `--dev` from the repository root to read `internal/web/templates/` and
`internal/web/static/` from disk on each request. Reload the page to see edits;
rerun `npm run build:web` after changing frontend sources in `internal/web/assets/`.
Use only a trusted local source tree: development file serving follows symlinks.
Without `--dev`, templates and static assets remain embedded in the binary.

The production component layer is Brine-owned, with no Tailwind or DaisyUI dependency.
Customize the plain CSS variables in `internal/web/static/theme.css` (no stylesheet
rebuild for variable-only edits).
Static assets are embedded in release binaries, so shipping theme changes requires
rebuilding the Go binary. Rebuild web assets after changing
`internal/web/assets/`. See
[the component and theme contract](docs/ui-components.md) for classes, palettes,
status semantics, editor variables and checks.

Layout:

```
cmd/brine            CLI entrypoint and flags
internal/agent       Local (and future remote) agent abstraction
internal/api         REST handlers
internal/auth        Sessions, CSRF, bearer token, credentials
internal/dill        Validation, formatting and source checks with the Dill library
internal/engine      Docker-compatible engine adapter
internal/git         git CLI wrapper
internal/httpx       Request timeouts and detached command contexts
internal/pkl         Pkl source helpers (engine/name detection)
internal/store       Filesystem stack and recipe stores
internal/web         HTMX handlers, templates, embedded assets
dill                 Dill: schema, command line and engine work (Brine uses dill/host)
```

## Limitations

- One local engine per Brine process. Each paired host runs its own agent and engine, and each stack deploys to one target: this machine or one paired host.
- No container stats where the engine reports none (Podman without cgroups), and no prune. The console is Docker only (this host, or a paired host that allows it) and does not support Dill-managed containers.
- Registry credentials are never stored. A pull on this machine or a paired host takes them for that one pull only. Dill deployments still rely on their existing registry authentication configuration.
- Notifications are outgoing webhooks only. Built-in [snapshots](docs/control-plane-recovery.md) cover Brine's own state only (not application data or remote agents), stay on the host unless you copy them, and are off by default.
- File-managed owner with invite-only, stack-scoped member roles; not a general-purpose RBAC system.

### Git trust boundary

Git operations run as the Brine service user, with its filesystem, network,
credentials and environment. Brine suppresses client hooks discovered through
`core.hooksPath`, including template-installed and intentionally configured
operator hooks; server-side hooks are not suppressed. This is not Git sandboxing:
Git configuration (including repository-local and operator configuration),
filesystem-monitor hooks configured via `core.fsmonitor`, credential and remote
helpers, SSH commands, filters selected by repository attributes, and transport
URLs can still execute programs or access and disclose data available to the service. Clone URLs may address local paths
or network services. Git output and errors can reach API/UI clients and sync
status. Only use trusted Git sources, repository metadata, configuration and
service credentials; do not expose Git operations to untrusted users. Isolation
of Git execution and network/credential access is required for hostile sources.
