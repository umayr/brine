# Security model

## Who reaches what

One table, `internal/auth/roles.go`, names the lowest role for each route. A
route it does not list is the owner's.

| Who | Reaches |
| --- | --- |
| Anyone | `/login`, `/api/health`, `/static/` |
| An agent | `GET /agent/connect`, proving its key inside the connection |
| A webhook sender | `POST /hooks/trg_<id>`, with a valid signature ([webhooks](webhooks.md)) |
| The metrics key | `GET /metrics` only, no query string ([metrics](metrics.md)) |
| A viewer | What is running, logs, deploy history and saved-data lists. No source, variables or secrets |
| A deployer | Also: source, plan, deploy, update, start, stop, restart, down, jobs, backups now, Git pull |
| The owner | Everything, by browser session or owner API token |

`TestEveryRouteIsClassified` asks every route as each of them.

Teardown, deleting, restoring or accepting data, skipping a save, taking over
and an emergency stop are the owner's, though they travel on a deployer's routes.
Container labels and mounts are shown to every role.

A refused role or token is in the audit log, by route, without the token.

### Personal tokens

**Settings → API tokens** makes one, with a role and an end date of at most a
year, after your password. It is shown once; `<data-dir>/people.json` keeps only
its hash. It ends at its date or when revoked, open streams with it. Changing the
sign-in does not revoke it. If `people.json` is damaged or unreadable, no personal
token is accepted and Brine does not rewrite it; the password, the API token and
the metrics key still work.

The **API token is the owner's full credential**, including
an emergency stop (`POST /api/containers/{id}/stop?emergency=true`) and forced
image removal (`DELETE /api/images/{id}?force=true`), also on a paired host with
`?host=<id>`. These are audited with the option.

These need a browser session and refuse the token: credentials and the metrics
key, source history, managed secret bindings, Git credentials, pairing and
revoking hosts, consoles, the stack page's deploy controls (plan, apply, cancel,
acknowledge, fence, target), and changes to webhooks. The token does deploy,
stop and tear down stacks through [the API](api.md#actions), and starts
[backups](control-plane-recovery.md). Reads without secrets accept it, including
audit export.

Browser changes (`POST`, `PUT`, `PATCH`, `DELETE`) need the CSRF token. No `GET`
starts anything, except the console WebSocket, which needs a one-time ticket from
a CSRF-checked `POST` and the right origin. Reading a host request's status saves
the host's answer.

## Sign-in

- Cookie is `HttpOnly`, `SameSite=Lax`; add `--secure-cookies` behind TLS. Brine
  does not terminate TLS.
- Passwords need at least 15 characters. **Settings → General** changes user name,
  password, API token and metrics key, each confirming your password. A sign-in
  change signs out all sessions and revokes the metrics key (the token stays).
  Flags and environment lock their fields; with both password and token set that
  way there is no credentials file and no metrics key.
- Sessions are in memory; a restart signs you out.
- 20 login or confirmation attempts per client IP in 5 minutes, successes
  included. Brine ignores forwarded headers, so **behind a proxy all users share
  one budget** and can lock each other out. Limit per client at the proxy. With
  10,000 addresses tracked, new ones are refused.
- `--no-auth` disables sign-in and CSRF. Loopback only, for development. Never
  proxy it.

## Hosts

The agent connects out over a WebSocket and runs its own TLS 1.3 inside it. The
agent learns Brine's key from the one-time join command (15 minutes, or until
restart); Brine learns the agent's at pairing. A proxy, self-signed certificate or
plain HTTP cannot read or alter it. Still put Brine behind TLS for your browser.

The host enforces its access level:

- **read-only:** inventory, logs, metrics. Environment values never leave the
  host.
- **deploy:** also deploys, start/stop/restart, image pull and removal, secret
  files and, if allowed, consoles. **Close to root on that host.**

Brine's own agent has deploy access. **Whoever signs in as the owner controls
every host with deploy access.** The engine socket is host-level control.
Dill and Pkl run with Brine's file permissions; do not put credentials in project
files or logs. Run only trusted [Git sources](git.md#git-trust).

## Uploaded projects

A target keeps the projects uploaded to it in a folder only the agent's user can
read. They can hold credentials. Copies that no kept record uses are removed
after a successful deploy.

## Backups

Restoring a backup also restores `people.json`, so **revoked tokens work again**
until you revoke them once more. A backup contains credential hashes, pairing and agent keys, Git credentials and
the webhook key with its signing secrets. **Treat it as secret** and encrypt it
before it leaves the host. See [recovery](control-plane-recovery.md). After a
restore, regenerate the API token and revoke the metrics key.

## Getting credentials back

| Lost | Do |
|---|---|
| Owner password | [Reset it](../README.md#first-login); set by flag or environment, change it there |
| API token | **Settings → General**, regenerate; the old one stops at once |
| Metrics key | It is never shown again; create a new one |
| `<data-dir>/hosts` | Restore it, or remove it and pair every host again |
| Webhook secrets | Rotate the endpoint or trigger |
| Git credential | Save a new one in **Settings → Git** and revoke the old one at the server |

## Data folder

`--data-dir` must be a real folder (no symlink), owned by Brine's user, mode
0700, with no ancestor that group or others can write (so not under `/tmp`) and
no ACL that grants access. `credentials.json` must be a regular file with one
link, mode 0600. Brine refuses anything else and does not repair it; fix or move
the folder yourself. File-based credentials need Linux or macOS; elsewhere, set
both the password and the token. One Brine uses a folder at a time. After editing
`credentials.json` by hand, restart.
