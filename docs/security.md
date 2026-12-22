# Security model

Who may do what, how hosts are trusted, what a backup holds and how to get
credentials back. The details live in the linked pages; this page is the
summary to check them against.

## Who may use each route

Every request passes sign-in before any route runs. Sign-in admits by an
explicit list, and anything not on it is the owner's:

| Who | What they reach |
| --- | --- |
| Anyone | `/login`, `/accept-invitation`, `/recover-member` (when a recovery relay is configured), `/api/health`, `/static/` files |
| An agent | `GET /agent/connect` only; it proves its key inside the connection (see [hosts and trust](#hosts-and-trust)) |
| A webhook sender | `POST /hooks/trg_<id>` only; the signature and timestamp are checked ([webhooks](webhooks.md)) |
| A **viewer** member | `GET /api/stacks/{stack}/containers` for the stacks granted to them |
| An **operator** member | That, and `POST /api/stacks/{stack}/{start,stop,restart}` for those stacks |
| An **admin** member | Those for every stack, and `GET /api/stacks` |
| A scoped key | `GET /api/stacks` (`stacks:list`), `GET /api/recipes` (`recipes:list`), one member's `GET /api/stacks/{stack}/containers` (a member key), or `GET /metrics` alone (`metrics:read`, see [metrics](metrics.md)) |
| The owner | Everything, with a browser session or the owner API token |

A scoped key lasts 1 to 90 days. The one exception is a `metrics:read` key, which
the owner may create with no end date, since nobody renews a scraper's key. It
still ends when revoked or when the owner's credentials change, and a key file
that gives any other key no end date is refused whole.

A member or key request with a query string or an encoded path is refused, so
`?emergency=true` and `?force=true` are never reached through them. `TestEveryRouteIsClassified` (`internal/server`) lists every
route with its class and checks each against real owner, member and key
credentials, so a new route that nobody classified fails the build.

A browser session must send its CSRF token with every `POST`, `PUT`, `PATCH`
and `DELETE`; an API token needs none, since a browser never sends it on its
own. No `GET` starts anything, except the console's WebSocket, which needs a
one-time ticket from a CSRF-checked `POST` and the configured origin. One `GET`
saves something: a host stack's status
(`/web/stacks/{name}/host/status?request=…`) asks the host for that request's
answer and keeps what the host said. It creates nothing new and sends nothing
to run.

### Owner API token or browser session

The owner API token is the owner's full credential, for automation. It can do
what the owner can through `/api`, including an emergency stop of a
Dill-managed container (`POST /api/containers/{id}/stop?emergency=true`) and a
forced image removal (`DELETE /api/images/{id}?force=true`), on this machine or
on a paired host with `?host=<id>`. Each is audited with the owner as the actor,
`bearer` as the means, and the option (`emergency`, `force`).

Routes that handle secrets, or that run a host-level shell, need a browser
session and refuse the token:

- credentials, members and scoped keys (**Settings → General**),
- backups, and the source history archive (**Settings → Backup**, Restore),
- managed secret bindings, the retired broker's migrate and remove, and Release
  of an old HTTPS target,
- pairing and revoking hosts,
- the console, on this machine or a host,
- host deploys: plan, apply, cancel, acknowledge, fence and target changes,
- webhook endpoint and trigger changes, which return signing secrets.

Reads that hold no secrets accept the token, including the audit log export
(`GET /settings/audit/export`), which suits log shipping: the
[audit log](audit-log.md) never holds a secret value.

## Hosts and trust

A host runs a Brine agent, which connects out to Brine over a WebSocket at
`/agent/connect`. Inside that WebSocket the two run their own TLS 1.3 session,
and each side proves its key:

- The agent learns Brine's key from the one-time join command, and refuses a
  Brine that does not hold it.
- Brine learns the agent's key at pairing, and refuses any other.

That inner session protects the connection whatever is in front of Brine: a
reverse proxy, a self-signed certificate or plain HTTP. Still put Brine behind
TLS for the browser (`--secure-cookies`), since sessions and the API token
travel over it. The join command holds a single-use secret valid for 15 minutes,
or until Brine restarts.

**What an agent can do.** It holds the host's engine socket, so it can do on
that host what the engine can. The host's access setting, chosen in the join
command and enforced on the host, limits what Brine may ask:

- **read-only:** container, image, network and volume inventory, logs, and
  metrics. Environment values never leave the host, only their names.
- **deploy:** also deploys with Dill, container start, stop and restart, image
  pull and removal, secret files under `/run/dill/secrets`, and, if the host
  allows it, a console in its containers. This is close to root on that host.

Brine's own agent, for stacks on this machine, holds Brine's engine socket and
runs with deploy access. Engine socket access is host-level control, so whoever
can sign in as the owner controls every paired host with deploy access. See
[connecting other hosts](hosts.md).

## What a backup holds

A snapshot (**Settings → Backup**, `POST /api/backup`) holds the data directory
and what it names: stacks and their Git clones, variables, the owner's
credentials and API token, members, scoped key hashes, paired hosts and the key
agents know Brine by, Brine's own agent's identity key and Dill journal, host
deploy records, the old HTTPS targets' pairing credentials, the webhook
database, the encrypted source history and the audit log. **It is secret
material**: encrypt it before it leaves the host. It does not hold the webhook or
source history keys, which are provisioned outside the data directory, or
anything given as a flag or environment variable. See
[control-plane recovery](control-plane-recovery.md).

Restoring old credential state brings back old passwords and keys and undoes
revocations made since. After a restore, rotate the API token, revoke the scoped
keys you no longer trust, and check the member list.

## Getting credentials back

- **Owner password (file-backed):** stop Brine, then run
  `brine --reset-owner-password --data-dir <dir> < <file-with-new-password>`. It
  replaces only the password. With `--auth-password` or `BRINE_AUTH_PASSWORD`,
  change it in the deployment configuration instead. See the README.
- **Owner API token:** **Settings → General → Regenerate**, which invalidates
  the old one at once. A token given by flag or environment is changed there.
- **Members:** with a recovery relay configured, a member resets their own
  password at `/recover-member` after verifying a mailbox; otherwise remove and
  re-invite them.
- **Scoped keys:** they cannot be shown again. Revoke and issue a new one.
- **The key agents know Brine by** (`<data-dir>/hosts`): restore it from a
  snapshot, or remove the folder and pair every host again.
- **Webhook signing secrets:** rotate the endpoint or trigger; the new secret is
  shown once.
