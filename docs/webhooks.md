# Webhooks and schedules

Incoming triggers let a signed request or a daily schedule plan, deploy, start,
stop or restart a stack, or sync its Git checkout. Outgoing endpoints send signed
events. They are on by default (never with `--no-auth`). Manage them, and turn
them off, under **Settings → Webhooks**; changes and secrets need a browser
session.

**The switch covers events and signed requests only.** While it is off, no event
is sent, a signed request is refused, and what was set up stays. An event of that
time is not kept for later; a delivery that was waiting goes out once it is on
again, unless it is over a day old. [Alerts](alerts.md), schedules,
[stack backups](stack-backups.md), [updates by themselves](deploying.md#updates-by-themselves)
and [starting apps again](reliability.md) go on, and each has settings of its own.

State is in `<data-dir>/webhooks`, with its encryption key beside the database,
so **any backup of the data folder holds the signing secrets**. If the key,
database or lock is missing or readable by others, Brine does not start. With the
switch off it starts without them: no alert is sent, no schedule runs and no app is
started again, and Needs attention says so. For the
flags see the [flag table](../README.md#flags).

## Triggers

**Incoming → Add trigger**: pick a stack on its target, an action, and either
leave **Daily at** empty (a signed webhook) or set it with an IANA **Time zone**
(a new schedule, here or elsewhere in Brine, starts with your browser's)
(a schedule, which has no address or secret). Each trigger grants that one
action on that stack and target; to change its kind, make a new one. An optional
**Ends** date makes it refuse afterwards and show in Needs attention. Pausing,
removing and rotating take effect at once. Deleting a stack deletes its
triggers; one left over from a stack that is gone says **stack deleted**, runs
nothing and can only be removed. There can be 100 triggers; the backup schedule
and the update rule each stack can have do not count.

Actions: **plan**, **deploy**, **update**, **start**, **stop**, **restart**,
**git-sync** (Git stacks) and **git push**. **Deploy** runs the images the
engine has, pulling only missing ones (or all with `pullPolicy = "always"`).
**Update** fetches newer images first, then deploys as a reviewed update does:
data is saved before it is replaced, and the stack's rollback setting applies.
It sends nothing when nothing is newer. A stack that is stopped, or has no
containers, is left as it is (`stack_stopped`), also by a schedule; a crashed one is
updated. A private registry needs a
[saved login](deploying.md#private-registries), or one the host has. Down and teardown are never
offered. Stop, start and restart need a target that lists them.

- A trigger runs only on the target it was made for. If the stack moved, it is
  refused (`trigger_target_changed`), and never runs elsewhere instead.
- **Deploy** plans, applies and waits, with the same refusals as the page:
  unresolved request, take-over, engine mismatch, unreadable source or secret,
  unavailable host, or a Dill refusal. It may replace a review you have open (your
  confirmation then says the review changed).
- **Plan** records its result in Activity and saves nothing, but uploads the
  project and writes secret files to the host.
- **Start** and **Restart** write secret files and send the project; unlike
  deploy they work on a stack Brine did not deploy.
- **Git sync** pulls only. Uncommitted edits to tracked files block it.
- Deploys follow the stack's
  [automatic rollback](going-back.md#automatic-deploys) setting.

A request may take as long as `--deploy-timeout` (30 minutes), fetching images
included; a backup, two hours.

Nothing is retried after a refusal. Refusals appear in Activity and the log. Source
that [an agent wrote](agents.md) is refused (`agent_source_not_planned`) until a
person's apply of it on the stack's page has succeeded, for every action, a plan and a
stop too. So is a stack that got other files with [another address of its
repository](git.md#another-address-branch-or-folder) (`repository_moved`), or whose
files were [restored](source-history.md#restore) (`source_restored`). **A scheduled
stop that is refused leaves the app running**; the [alert](alerts.md) says so. The
page's own **Stop** still works.

## Schedules

A time is queued when it comes and **may start up to an hour late**; one request
per stack at a time, two stacks at a time on each target (backups aside). A time
missed while Brine was down runs if Brine returns within the hour; after that it
is recorded as not run. One in the hour the clocks skip in spring runs right after
it, a repeated autumn hour runs once, and after a long outage only the newest
missed time is recorded. A queued request not started within an hour is never sent
later. Paused or expired triggers record nothing. See also [stack backups](stack-backups.md),
[runs](runs.md) and [updates by themselves](deploying.md#updates-by-themselves),
which the list in Settings shows but the stack's page changes.

## Signed requests

POST to `/hooks/<trigger-id>`:

```json
{"id":"your-unique-request-id"}
```

Headers: `Content-Type: application/json`, `Brine-Timestamp` (Unix seconds) and
`Brine-Signature`: `v1=` plus lowercase hex HMAC-SHA256 of
`timestamp + "." + raw_body`. The key is the **text** of the secret shown once;
do not hex-decode it. The timestamp must be within five minutes. Bodies are at
most 4096 bytes and cannot name actions,
targets, commands or values; no query-string authentication.

The answer is `202` with the request's record. Send the same body (fresh
timestamp and signature) to read it again without running it. Reusing an ID with
different bytes is a conflict.

## Unknown and unresolved requests

A request stays **Running** until the deploy record has a final answer, also
across restarts. One accepted or uncertain request holds its stack/target. After a
crash a running request becomes **unknown** and is **never replayed**. A request
record that cannot be read is set aside, logged and counted on the page, and the
queue goes on. One that may have run stays **unknown** and holds its stack, until
the deploy it sent has an outcome in the stack's History or you acknowledge it
there.

Under **Incoming → Unresolved requests** (or
`GET /api/webhooks/requests?unresolved=1`, with `cursor` from `next_cursor`), check
the target and then **Release** the stack. That only releases Brine's block: it changes no
outcome and retries nothing. Unknown records are kept until then. If Brine cannot read or write these records (full
disk), workers retry and Needs attention says so.

## Git push from a forge

Starts a stack's [auto-deploy](git.md#auto-deploy) on push from GitHub, Forgejo
or Gitea. Needs auto-deploy on.

1. **Add trigger**, choose the stack and **Git push**. Copy address and secret.
2. In the repository's webhook settings add them, with content type
   `application/json` and push events only.

The forge must reach Brine, and the stack's Git URL must use the host name the
forge sends. Requests are authenticated by `X-Hub-Signature-256` (or
`X-Forgejo-Signature` / `X-Gitea-Signature`), up to 10 MiB. A delivery ID seen
before does nothing while it is kept; ping, other events, branches and
repositories answer `200`. One push can wait behind a running one; more get
`409`. A push that gets `409`, or finds the stack busy, is pulled within 30
seconds, and again until the stack is free. These signatures carry no timestamp,
so a replay can only start a pass Brine would run anyway.

## Outgoing events

Endpoints are limited by stack. **HTTPS only**: no credentials, query, fragment,
redirects or proxies. Private receivers need
`--webhooks-allow-private-cidr`; loopback, link-local, metadata and multicast are
never allowed (an [alert destination](alerts.md) has its own choice). DNS is
checked and the connection pinned to a permitted address.

Each POST carries `Brine-Event-ID`, `Brine-Delivery-ID`, `Brine-Timestamp` and
`Brine-Signature` (as above). **Verify the raw bytes, check a five-minute window,
and deduplicate by event ID**: delivery is at least once and unordered. Only 2xx
counts. Network errors, `408`, `429` and `5xx` are retried with backoff (honouring
a bounded `Retry-After`), up to 8 attempts or 24 hours; other answers need you.
Each endpoint gets one delivery at a time, and a slow one holds up no other, nor any
alert.
Redeliver by hand; it never repeats a deploy. Changing a destination cancels
pending deliveries and issues a new key; rotating cancels old-key deliveries.
`webhook.test` checks connectivity only. A failed delivery says nothing about the
deploy.

Events never carry source, environment values, secrets or logs. An event that no
endpoint takes is not kept. While `--webhooks-max-pending` deliveries wait, new
ones are made as soon as there is room; [alerts](alerts.md) do not wait for them.

| Events | When |
|---|---|
| `operation.accepted`, `.started`, then `.completed`, `.rejected` or `.outcome_unknown` | Any deploy, start, stop, restart, down, teardown, recover or backup sent to an agent, from any caller. Carries Dill's outcome, and a `version` that is the same for the same files and images. `rolled_back` is a failure. An unknown stays unknown |
| `deploy.waiting_for_approval` | A deploy by a trigger, Git, a token or the API was planned on a stack that [needs a second person](deploying.md#needs-a-second-person) |
| `git.sync.started`, `.completed`, `.failed`, `.outcome_unknown` | Git sync; `completed` has `changes_detected` |
| `stack.created`, `.updated`, `.deleted` | Stack records changed; `reconciled: true` if recovered after a crash |
| `schedule.skipped`, `brine.backup_succeeded`, `brine.backup_failed` | A scheduled time passed without a run; Brine's own backup ended |
| `image.update_available` | A [newer image](deploying.md#newer-images) was found for a stack, once for each new digest. Names the stack only |
| `image.pin_outdated` | As above, for a recipe that pins a digest: an update does not fetch the new one |
| `image.version_available` | A [later version](deploying.md#later-versions) was found for a stack, once for each. Names the stack only |
| `stack.broken`, `stack.recovered` | [An app broke](alerts.md#an-app-broke), and is fine again. `services` names up to 16. In `stack.broken`, `service_words` says what is wrong with each, in the same order: `crashed`, `killed`, `restarting`, `unhealthy` or `no network` |
| `stack.storage_late`, `stack.storage_back` | An app [waits for its storage](reliability.md) too long or lost it while running (`reason`), and it is over |
| `stack.restarts_spent` | An app is still unhealthy after its restarts |
| `stack.move_waiting` | A [move](moving-a-stack.md#with-brine) of the stack stopped and needs a person. `reason` says why |
| `container.state_changed`, `container.health_changed`, `stack.health_changed`, `target.connectivity_changed` | Observed, not commands |

A terminal operation event that saved, restored or removed saved data has
`snapshots`: up to 16 of `{service, operation, state, id}`, operation `save`,
`restore`, `expire` or `remove`. A failed or unknown removal does not fail the
operation, so read them on success too.

**Observations** sample Brine's own host every 5 seconds and paired hosts about
once a minute, at most 1024 containers on each, so a brief change can be missed.
The first sight is a baseline, not an event. Only what changed is written to
disk. Unreadable is **unavailable**, never stopped or healthy. Health comes from
the engine's health check; a container without one is `not_configured`. An unreachable host sends one connectivity event and keeps the
last values; none is sent in the two minutes after start.
