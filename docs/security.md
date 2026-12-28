# Security model

## Who reaches what

One table, `internal/auth/roles.go`, names the lowest role for each route. A
route it does not list is the owner's.

| Who | Reaches |
| --- | --- |
| Anyone | `/login`, `/login/factor`, `/api/health`, `/static/` |
| An agent | `GET /agent/connect`, proving its key inside the connection |
| A webhook sender | `POST /hooks/trg_<id>`, with a valid signature ([webhooks](webhooks.md)) |
| The metrics key | `GET /metrics` only, no query string ([metrics](metrics.md)) |
| A viewer | What is running, logs, deploy history with the last output of what failed, saved-data lists, [runs](runs.md) and update notices. No source or its versions, variables, secrets or label values |
| A deployer | Also: source, plan, deploy, update, start, stop, restart, down, jobs, backups now, planning and starting a run, Git pull, checking for newer images, making a [shared network](containers.md#shared-networks). A go back can also pause Git auto-deploy |
| A limited token | The API routes [below](#limited-tokens), for the stacks it was made for. Nothing else |
| An agent's token | `/api/agent/*` and, when switched on, `/mcp`, for the stacks it was made for ([below](#agents)). Nothing else |
| The owner | Everything, including alerts, checks of unsaved text and starting from a Compose file, by browser session or owner API token |

`TestEveryRouteIsClassified` asks every route as each of them.

Teardown, deleting, restoring or accepting data, skipping a save, taking over
and an emergency stop are the owner's, though they travel on a deployer's routes.
So is every check, format or conversion of text sent with the request, the check
while typing included: evaluating Pkl reads the stack's and global variables. It
never uses the network, and from outside the stack's folder it reads only the
`.pkl` files that a stack from Git [imports from its own
repository](git.md#files-that-stacks-share). A deployer validates what is saved. Below deployer, containers carry
label names without their values; mounts are shown to every role.
An owner can also make a stack [need a second
person](deploying.md#needs-a-second-person).

A refused role or token is in the audit log, by route, without the token.
What deployers and viewers do is kept in [files of their
own](audit-log.md#storage), so that what one sends cannot push anyone else's
entries out; refusals are also limited for each account.

### Personal tokens

**Settings → API tokens** makes one, with a name of lowercase letters, digits,
`.`, `-` and `_`, a role and an end date of at most a year, after your password.
The audit log calls it `token:<name>`, followed by whose it is for a person's.
Someone who signed in [through a provider](sign-in.md#sign-in-through-a-provider) makes their own, up to
their role, within ten minutes of proving who they are there (or with the
owner's password). Such a token does no more than its person may now, and works
only while they are enabled and signed in within the last 30 days. You revoke
your own; an owner revokes anyone's. It is shown once; `<data-dir>/people.json`
keeps only its hash. It ends at its date or when revoked, open streams with it.
Changing the sign-in does not revoke it. If `people.json` is damaged, unreadable
or changed while Brine runs, no personal token is accepted, nobody signs in
through the provider and Brine does not rewrite it, until it is restarted; the
password, the API token and the metrics key still work.

### Limited tokens

A token of the kind **Limited** is for a script or the [command line](command-line.md):
chosen stacks, or all, and one right.

| Right | Allows |
| --- | --- |
| read | The stacks and their containers, their logs, requests and their results, image updates found, snapshots, backups, runs and what [needs attention](api.md#needs-attention) |
| plan | Also: plan, which shows the values a deploy would change and replaces a plan that waits, and check for newer images |
| deploy | Also: apply a plan, update, start, stop, restart and run jobs |

- It reaches only the routes listed in `internal/auth/limited.go`; any other is
  refused, also one added later. So it never reads source, variables, secrets,
  settings, hosts, images, metrics or the audit log, and never makes a token,
  approves for a second person or accepts an agent's draft.
- A stack is known by when it was made, not only by its name: one deleted and made
  again is not in the token. Another stack gets the same `404` as one that does not
  exist. Lists leave out other stacks, and runs that hold one. Where a plan finds a
  port taken, a token for chosen stacks is not told by what.
- What a host itself says when it refuses is passed on as it is, and can name what is
  in the way.
- It does no more than whoever made it may do now, and everything said of personal
  tokens above holds for it. The list shows the day and hour it was last used.
- The hashes are in `<data-dir>/limited-tokens.json`. If that is damaged, unreadable
  or changed while Brine runs, only limited tokens stop. An older Brine does not read
  the file, so it accepts none of them and keeps the others.

An owner sets on the same page how long a new token is offered to last: 90 days
unless changed, a year at most.

### Agents

A token with the role **Agent** lets a coding agent read chosen stacks and leave
**drafts** of changes. It is not a step between the other roles: it reaches only
its own routes, and none of them deploys, starts, stops, removes or runs
anything, or reads a secret. Only the owner makes one, for stacks they choose,
and see what [needs attention](api.md#needs-attention) on them,
with three more rights that are off at first: reading those stacks' logs, reading
the values of their variables, and proposing new stacks. A stack made anew under
the same name is not covered.

**With the right to variables' values, an agent can learn every value its recipes
may read**: it writes the program that reads them. Without it, checks run with
stand-ins (as many digits for a number, `true` for a boolean, `<NAME>` for anything
else), a draft that reads variables is planned only for you, and a plan leaves out
what fields are now, except images and ports. **A plan can still confirm a guess of
a value that runs, at most 20 an hour for each stack over all such tokens, so keep
short secrets out of variables.**

It reads those stacks' files whole, so **anything secret typed into a recipe is
read with it**. Logs can hold private data, and text in them can try to steer the
agent; they are sent marked as data.

- **A draft** is kept in `<data-dir>/drafts`, apart from the stack. Deploys,
  auto-deploy, triggers and backups never see it. It ends after 14 days, or with
  its stack.
- **Checking and planning one** uses a private copy, reads no file
  outside that copy, writes no secret file and changes nothing. It takes at most 45
  seconds. It is given only the variables that the stack's saved files have as
  `dill.variable("NAME", …)`, `dill.required("NAME")` or `dill.optional("NAME")`,
  in a comment too; others are named,
  not given.
- **Its memory is not bounded well.** On Linux Pkl gets a data limit of 512 MB.
  Many small objects stop there (475 MB measured), but one large allocation does
  not: it is taken before the limit is noticed. Measured with Pkl 0.31.1: a text of
  1.2 GB took 1.2 GB, two of 0.4 and 2.1 GB took 2.4 GB, for a second or two. A limit on
  address space does not help: Pkl reserves 33 GB, does not start below that and
  takes the same above it. So Brine evaluates one draft at a time, on all hosts
  together, and a host never two. Leave a machine 2.5 GB free if agents may use it.
- **Accepting one** takes an owner in a browser session, on a page that shows
  every changed line, with the real values, and what the draft newly asks of the
  host. Before any check, it lists by file and line each place, comments
  included, that has the word `read` in another form than the two above, an import
  whose address is not written out, `uri`, `pkl:reflect` or `pkl:Project`, or a first
  line `#!`. A change that cannot be shown whole cannot be accepted. Accepting
  saves the files as the stack's source and deploys nothing. It is refused when the
  draft or the source changed since. Where a stack [needs a second
  person](deploying.md#needs-a-second-person), whoever made the token and whoever
  accepted both count as authors.
- **After Accept the stack is held: only a signed-in person's own Plan or Apply
  evaluates its source with variables.** Nobody has seen its plan yet. So schedules, triggers, auto-deploy,
  [runs](runs.md), backups, jobs and every call of the API are refused (`agent_source_not_planned`),
  a plan and a stop too: **a scheduled stop then leaves the app running**. The pages
  say "Not checked" and list no jobs. The page's own **Update** and a single
  service's buttons are refused as well.
  - **What ends it:** an **Apply** on the stack's page that succeeds, or putting the
    whole source back as it was. One that was declined, failed, did part of it or whose
    end is unknown does not, nor does an edit on top or a file's new name. If the files
    or the entrypoint changed after **Plan**, plan and apply once more.
  - **What still works:** your **Stop** and **Down** of the whole stack, and deleting
    it. They find the containers by their labels and read none of the source, so no
    hooks run.
  - **Secret files:** a typed value has to be on the host before you can plan, so Brine
    looks up which files the source asks for, with made-up variables. After a restart a host gets the files of the last deploy.
  - If Brine cannot read whether a stack is held, it is (`agent_source_unknown`). A
    stack that got other files with [another address of its
    repository](git.md#another-address-branch-or-folder) is held the same way
    (`repository_moved`), and so is one whose files were
    [restored](source-history.md#restore) (`source_restored`).
- **Saved [registry logins](deploying.md#private-registries) stay out of it.** A draft's
  check and plan send none to a host, and an agent is not told of any. The draft's page tells
  you which new images would be pulled with one.
- **The check and the plan say what the draft gives now.** A recipe can give
  something else later, also after you applied its plan, so mind the listed lines.

**Settings → Agents** switches the MCP server at `/mcp` and each of its tools; it
is off at first. Switching anything on takes a browser session and the password:
there is no flag, variable or API for it. While it is off, or its settings
(`<data-dir>/agents.json`) cannot be read, `/mcp` answers 404. The switches are
the MCP server's: the same token works on `/api/agent/*` either way, so revoke
the token to stop an agent.

### The API token

The **API token is the owner's full credential**, including
an emergency stop (`POST /api/containers/{id}/stop?emergency=true`) and forced
image removal (`DELETE /api/images/{id}?force=true`), also on a paired host with
`?host=<id>`. These are audited with the option.

These need a browser session and refuse the token: credentials and the metrics
key, [files of a stack](#files-of-a-stack), managed secret bindings and typed secret values, Git credentials, registry logins, pairing and
revoking hosts, consoles, the stack page's deploy controls (plan, apply, cancel,
acknowledge, fence, target), a stack's
[update rule](deploying.md#updates-by-themselves), changes to People, and changes to webhooks. The token does deploy,
stop and tear down stacks through [the API](api.md#actions), and starts
[backups](control-plane-recovery.md). Reads without secrets accept it, including
audit export.

Browser changes (`POST`, `PUT`, `PATCH`, `DELETE`) need the CSRF token. No `GET`
starts anything, except the console WebSocket, which needs a one-time ticket from
a CSRF-checked `POST` and the right origin. Reading a host request's status saves
the host's answer.

## Pages

- No other site can show Brine in a frame, and a page loads from and sends to
  Brine only.
- Only Brine's own script files run, and the scripts a page is sent with, marked
  anew for each answer. A script in text Brine shows does not run. Styles are not
  limited this way: the editor and the console write their own.
- The length of a compressed answer can tell something of what it holds, so only
  the lists that pages read again and again are sent gzipped: Dashboard, Stacks,
  Containers, Images, a host's group and what needs attention. They show no key,
  code or variable value, and one that holds your CSRF token is sent as it is.
  Pages and streams are not compressed.

## Sign-in through a provider

Off unless [its flags](sign-in.md#sign-in-through-a-provider) are given; a session cannot add or change a
provider.

- Authorization code with PKCE, `state` and `nonce`, held by Brine and tied to a
  10-minute, single-use `HttpOnly` cookie. The ID token's signature (asymmetric
  only), issuer, audience, authorized party, expiry and nonce are checked, and
  UserInfo must name the same subject.
- The provider's answers are limited to 1 MiB and 10 seconds, redirects stay on
  one host, and only `https` is used (`http` for a loopback issuer).
- The client secret is read from a private file and never shown or logged.
- A failed sign-in tells the browser nothing but that; the reason, without codes
  or tokens, goes to the log and the audit log.
- `<data-dir>/people.json` holds each person's handle, issuer, subject, name,
  e-mail, role, whether disabled and last sign-in, and the handles of people no
  longer listed, so that no one else gets them. Restoring a backup brings back disabled people and
  revoked tokens.
- **Disable**, or a role change, stops that person's sessions, tokens, open
  streams and consoles at once. An operation already sent to a host finishes.
- Signing out ends Brine's session only. Brine is not told when someone signs out
  or is removed at the provider: see [when roles apply](sign-in.md#roles).
- The local owner cannot be disabled, lowered or removed from People.

## Sign-in

- Cookie is `HttpOnly`, `SameSite=Lax`; add `--secure-cookies` behind TLS; an
  `https` `--public-url` does the same. Brine does not terminate TLS.
- Passwords need at least 15 characters. **Settings → General** changes user name,
  password, API token and metrics key, each confirming your password. A sign-in
  change signs out all sessions and revokes the metrics key (the token stays).
  Flags and environment lock their fields. A password changed there does not
  revoke the metrics key.
- Sessions are in memory; a restart signs you out.
- With a [second factor](sign-in.md#a-second-factor), the right password gives no
  session, only a cookie for `/login/factor` that lasts five minutes and opens
  nothing else. Factors are changed only by a browser session of the local login.
  A passkey's signature is checked for its address and challenge; Brine asks for
  no attestation, so it does not know what kind of device made it.
- `<data-dir>/factors.json` (0600) holds the secret of one-time codes, public keys
  of passkeys and hashes of recovery codes. If it is damaged, unreadable or changed
  while Brine runs, nobody signs in with the password until it is repaired or
  [removed](sign-in.md#a-second-factor); the provider and tokens still work.
  Brine v0.37.0 and older ignore it and ask for the password only.
- `/login/oidc` does not follow a link from another site.
- 20 sign-in attempts per client address in 5 minutes, successes included; an
  IPv6 /64 counts as one address. Sign-ins through a provider are counted apart.
  A password given to confirm something is counted for the session or person
  giving it. Brine tracks 10,000 at once; past that, a new one takes the place of
  the oldest, so that nobody can use the places up.
- Brine ignores forwarded headers, so **behind a proxy all users share one
  address** and can lock each other out, unless you name the proxy with
  `--trusted-proxy` (an address or CIDR, repeatable). From those addresses alone
  `X-Forwarded-For` is read, from the right, up to the first address that is not
  one of them; limits and the audit log use that one. Name only proxies that set
  the header themselves or add to it.
- One address has at most 256 connections open at once, of 1024 in all, and more
  are closed. An IPv6 /64 counts as one address, and a trusted proxy has no limit
  of its own.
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
  files and, if allowed, consoles. When the owner
  [brings a running app in](deploying.md#bring-in-a-running-app), its
  environment values are sent to Brine and saved as variables. It also reads and
  writes the data of a stack that moves. **Close to root on that host.**

To plan, deploy or check a stack, Brine sends its host the values of the stack's own
variables and of **all** shared ones, also those the recipe does not read: which
ones it reads is known only once the host evaluates it. Keep a value that not
every host may see on the stack's own Variables tab, or make it a
[secret](secrets.md).

The container that copies a moving stack's data has no network, a read-only root
and only the capabilities that file owners need; the old host's data is mounted
read-only in it. The new host compares a hash of what it wrote with the old
host's before the stack can start there.

**Self-upgrade** (`--self-upgrade`, on with deploy access, a choice with
read-only) lets Brine tell a host to run a later release of its agent. Brine
names only a version: the host pulls that tag from the repository its own image
came from, takes only a release tag, and never an older one. So Brine cannot
have it run another image. Whoever can publish to that repository decides what
runs, as with any upgrade, and the new agent gets the old one's mounts, among
them the engine's socket. For a read-only host that means this trust is wider
than reading: leave it off where that matters.

### Files of a stack

[Looking into a stack's data](stack-data.md) is off until an owner turns it on for a
host. While it is off its addresses answer 404 and no agent is asked. Every request
needs an owner's browser session and the CSRF token, and carries the path in its
body, so no path is in an address.

The agent finds what may be opened in the containers' own mounts at each request. A
container of the kind that copies a moving stack's data reads it: no network, a
read-only root, the data mounted read-only, no capability but to read files of any
owner, 256 MiB of memory and 64 processes. It is removed afterwards, or when the agent
starts again. It opens each part of a path without following links, so a link
swapped in meanwhile leads nowhere. Files are sent as downloads that a browser never
runs, and texts are escaped. Brine stores none of it. **What a file holds is not
checked: a password in one is shown.**

Brine's own agent has deploy access. **Whoever signs in as the owner controls
every host with deploy access.** The engine socket is host-level control.
Dill and Pkl run with Brine's file permissions; do not put credentials in project
files or logs. Run only trusted [Git sources](git.md#git-trust).

## Uploaded projects

A target keeps the projects uploaded to it in a folder only the agent's user can
read. They can hold credentials. Copies that no kept record uses are removed
after a successful deploy.

## Backups

Drafts, the settings of the MCP server and those of **Settings → Files** are not
backed up, so both are off after a restore. Restoring a backup also restores `people.json` and `limited-tokens.json`, so **revoked tokens work again**
until you revoke them once more. A backup contains credential hashes, the secret of [one-time codes](sign-in.md#a-second-factor), pairing and agent keys, Git credentials,
registry logins and the webhook key with its signing secrets. **Treat it as secret** and encrypt it
before it leaves the host. See [recovery](control-plane-recovery.md). After a
restore, regenerate the API token and revoke the metrics key.

## Getting credentials back

| Lost | Do |
|---|---|
| Owner password | [Reset it](../README.md#first-login); set by flag or environment, change it there |
| Second factor | A recovery code, or [remove them on the host](sign-in.md#a-second-factor) |
| API token | **Settings → General**, regenerate; the old one stops at once |
| Metrics key | It is never shown again; create a new one |
| `<data-dir>/hosts` | Restore it, or remove it and pair every host again |
| Webhook secrets | Rotate the endpoint or trigger |
| Git credential | Save a new one in **Settings → Git** and revoke the old one at the server |
| Registry login | Save a new one in **Settings → Registries** and revoke the old one at the registry |

## Data folder

`--data-dir` must be a real folder (no symlink), owned by Brine's user, mode
0700, with no ancestor that group or others can write (so not under `/tmp`) and
no ACL that grants access. `credentials.json` must be a regular file with one
link, mode 0600. Brine refuses anything else and does not repair it; fix or move
the folder yourself. ZFS, Btrfs and ext4 with ACLs switched off are fine. NFS,
SMB and FUSE are refused where they cannot say whether a file has an ACL.
File-based credentials need Linux or macOS; elsewhere, set both the password and
the token. One Brine uses a folder at a time. After editing `credentials.json` by
hand, restart.
