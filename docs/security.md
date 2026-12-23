# Security model

Who may do what, how hosts are trusted, what a backup holds and how to get
credentials back. The details live in the linked pages; this page is the
summary to check them against.

## Who may use each route

Every request passes sign-in before any route runs. Sign-in admits by an
explicit list, and anything not on it is the owner's:

| Who | What they reach |
| --- | --- |
| Anyone | `/login`, `/api/health`, `/static/` files |
| An agent | `GET /agent/connect` only; it proves its key inside the connection (see [hosts and trust](#hosts-and-trust)) |
| A webhook sender | `POST /hooks/trg_<id>` only; the signature and timestamp are checked. A [Git push trigger](webhooks.md#git-push-from-a-forge) takes the forge's signature, which has no timestamp: a captured delivery sent again can only start the auto-deploy Brine would run anyway |
| The metrics key | `GET /metrics` alone ([metrics](metrics.md)) |
| The owner | Everything, with a browser session or the owner API token |

The metrics key has no end date. It ends when replaced or revoked, or when the
owner changes or resets their sign-in. It is refused on any other route, method
or path, and with a query string. `TestEveryRouteIsClassified`
(`internal/server`) lists every route with its class and checks each against the
real owner and metrics key, so a new route that nobody classified fails the
build.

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

- credentials and the metrics key (**Settings → General**),
- backups, and the source history archive (**Settings → Backup**, Restore),
- managed secret bindings,
- Git credentials (**Settings → Git**),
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
  pull and removal, secret files in the agent's own folder, and, if the host
  allows it, a console in its containers. This is close to root on that host.

Brine's own agent, for stacks on this machine, holds Brine's engine socket and
runs with deploy access. Engine socket access is host-level control, so whoever
can sign in as the owner controls every paired host with deploy access. See
[connecting other hosts](hosts.md).

## What a backup holds

A snapshot (**Settings → Backup**, `POST /api/backup`) holds the data directory
and what it names: stacks and their Git clones, variables, the hashes of the
owner's password, API token and metrics key, paired hosts and the key
agents know Brine by, Brine's own agent's identity key and Dill journal, host
deploy records, the webhook
database **and its key**, which lies beside it (so the database's encryption does
not protect a backup), the saved Git tokens and SSH keys, the encrypted source
history and the audit log. **It is secret material**: encrypt it before it leaves
the host. It does not hold the source history key, which is provisioned outside
the data directory, or anything given as a flag or environment variable. See
[control-plane recovery](control-plane-recovery.md).

Restoring old credential state brings back the old password, token and key and
undoes revocations made since. After a restore, regenerate the API token and
revoke the metrics key.

## Getting credentials back

- **Owner password:** stop Brine, then run
  `brine --reset-owner-password --data-dir <dir>` on its machine. It prints a new
  password once and revokes the metrics key. With `--auth-password` or
  `BRINE_AUTH_PASSWORD`, change it in the deployment configuration instead. See
  the README.
- **API token:** **Settings → General → Regenerate**, which stops the old one at
  once. A token given by flag or environment is changed there.
- **Metrics key:** it cannot be shown again. Replace it.
- **The key agents know Brine by** (`<data-dir>/hosts`): restore it from a
  snapshot, or remove the folder and pair every host again.
- **Webhook signing secrets:** rotate the endpoint or trigger; the new secret is
  shown once.
- **Git credentials:** they are never shown again. Save a new one for the host in
  **Settings → Git**, and revoke the old one at the host.
