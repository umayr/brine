# REST API

Routes are under `/api` and need `Authorization: Bearer <api-token>` or a
signed-in session (with its CSRF token for changes). `/api/health` is public.
The token is the owner's API token or a personal one, whose
[role](security.md#who-reaches-what) may refuse the route with `403`. A
[limited token](security.md#limited-tokens) reaches only a few routes, of its own stacks.
Some actions need a browser session: see [security](security.md).

```sh
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://localhost:8080/api/stacks
```

## Stacks

A stack is addressed by its host and its name: `/api/stacks/{host}/{name}`. `{host}`
is the [host's name](hosts.md), and `local` is always Brine's own host. The list
gives each stack's `host` by name, so read it again after a host is renamed. All `.../` routes below
start with that address.

| Route | Does |
|---|---|
| `GET/POST /api/stacks` | List, create with `{"name":"…","pkl_content":"…","host"?}`; without `host` it is on Brine's own |
| `POST /api/stacks/git` | Create with `{"name":"…","host"?,"git":{"url":"…","branch":"…"},"entrypoint":"compose.pkl"}`; only the name and URL are required. A stack in a subfolder needs `"folder"` in `git`, and `"submodules":true` fetches its [submodules](git.md#submodules). An unknown or missing field is named |
| `GET/PUT/DELETE /api/stacks/{host}/{name}` | Read, write, [delete](#delete) |
| `GET .../validate`, `.../plan`, `.../containers` | Read. `plan` saves no review |
| `GET .../containers/{container}/logs` | A container of the stack, by name or ID: its logs as [events](containers.md), `?tail=100&follow=true` |
| `GET .../requests`, `/{id}` | [Requests to the host](#plan-then-apply) |
| `GET .../files`, `GET/PUT/DELETE .../files/{file}` (a `PUT` of `{"content":"…"}` also makes a new file), `POST .../entrypoint` | Stack files. A `PUT` of a file or stack accepts `If-Match` with the SHA-256 of the old content and answers `412` if it changed |
| `GET .../versions?skip=&limit=`, `GET .../versions/{number}` | The kept [versions](source-history.md) of the files, newest first, and one with its files. `"more"` says there are older ones; `limit` is 50, at most 200. `503` with `history_off` when none are kept, `500` with `history_unreadable`, `409` for a Git stack |
| `GET/PATCH .../git`, `POST .../git/pull` | [Git](git.md). `submodule_commits` lists each submodule's `path`, `commit` and `error` |
| `GET/POST /api/repositories` | [Repositories](git.md#a-repository-with-many-stacks). Connect with `{"url":"…","branch":"…","folder":"…","poll_interval":"5m","submodules":false}`; only `url` is required. Owner |
| `GET/DELETE /api/repositories/{id}` | Its folders, each `added`, `not added`, `gone` or `unknown`; or remove it |
| `POST /api/repositories/{id}/sync` | Fetch now; answers the stacks that `moved`. `{"use_remote":true}` takes a rewritten branch |
| `POST /api/repositories/{id}/stacks` | `{"stacks":[{"folder":"web","name":"web","host":""}]}`; each answers with its own `error` |
| `POST /api/repositories/{id}/place/review` | What [another address](git.md#another-address-branch-or-folder) would do: `{"url","branch","folder","poll_interval","submodules"}`, each optional. Answers a `token`, the `stacks`, each with the files that differ and whether it is then `held`, and the `new` folders. Changes nothing |
| `POST /api/repositories/{id}/place` | The same body with that `token` makes the change. `409` changed nothing: something is open on a stack, or it is not what was reviewed; or, if it says so, the change is made and Brine is still completing it. `poll_interval` alone needs no token |
| `GET/POST /api/repositories/{id}/switch` | `GET ?stack=&folder=` shows the difference and a `token`; `POST {"stack","folder","token"}` switches |
| `PUT /api/repositories/{id}/changes` | `{"allow_changes":true}` allows [changes from Brine](git.md#changes-from-brine). Only an owner's browser session, no token |
| `GET/DELETE .../change` | The pending change of a repository's stack: its `state` (`pending`, `conflict`, `unknown`), files and `token`; or discard it. `404` if there is none |
| `PUT/DELETE .../change/files/{file}` | Add a file's `{"content":"…"}`, or its deletion, to the change. `If-Match` as for stack files |
| `POST .../change/push` | `{"token":"…","message":"…"}` commits and pushes what `GET` showed. `204` once the branch has the commit; `409` changed nothing; after `502` read the `state` |
| `POST .../change/keep` | `{"token":"…"}` settles a conflict in favour of the change. Pushes nothing |
| `GET/POST .../git/push` | See [push](#git-push) |
| `PUT .../auto-rollback` | `{"auto_rollback":true}` ([automatic deploys](going-back.md#automatic-deploys)) |
| `GET/POST .../backup` | [Backups](stack-backups.md#api) |
| `GET .../move` | The stack's last [move](moving-a-stack.md#with-brine): `state` (`moving`, `cancelling`, `returning`, `done`, `cancelled`, `refused`, `returned`), `step`, `waits_for_person` with the `reason`, `from`, `to`, and `items` with their size and `state`. `404` if there was none. Only a browser session starts or changes one |

## Actions

`POST .../up`, `/start`, `/stop`, `/restart`, `/down`, `/teardown` plan and apply
in one call and wait. Refusals send nothing. The answer ends `[brine:done]`,
`[brine:error]` or `[brine:unknown]`. A declined run lists its checks as
`[brine] check {json}` lines, or says why in a `[brine] Nothing was changed. The
host said: …` line. A request is refused while another is open. An
unknown body key is `400`.
Where the stack [needs a second person](deploying.md#needs-a-second-person), a
call that deploys or removes anything is refused with `waiting_for_approval` and
its plan is left for a person to approve. A token never approves.
Where an [agent](security.md#agents) wrote the source, every one is refused, `/stop`
and `/down` included, and so are `GET .../plan` and `GET .../validate`:
`agent_source_not_planned` until a person's apply of it on the stack's page has
succeeded, and `agent_source_unknown` when that cannot be read. After a repository's
[address changed](git.md#another-address-branch-or-folder), a stack that has other files
there is refused the same way, with `repository_moved`, and one whose files were
[restored](source-history.md#restore) with `source_restored`. Only `/recover` and
deleting the stack by its typed name still work.
On a paired host `up`, `down` and `teardown` are refused for a stack Brine did not
deploy. While a stack is [being moved](moving-a-stack.md#with-brine), everything
that would act on it is refused with `stack_moving`.

| Route | Body |
|---|---|
| `.../plan`, `.../apply` | [Plan, then apply](#plan-then-apply) |
| `.../up` | Optional `"rollback": true`, `"remove_snapshots": true` (both off when omitted) |
| `.../teardown` | `{"confirm":"<stack name>"}` |
| `.../update/pull` | Optional `{"credentials":[{"registry":"…","username":"…","password":"…"}]}` (signed-in session only), `rollback`, `remove_snapshots`. Returns `request_id` (empty when up to date), `up_to_date`, `pulled`, `images`, `not_pulled` and `plan` |
| `.../update` | `{"request":"<request_id>"}` |
| `.../job` | `{"job":"name"}`, `"retry_job": true` to retry. Errors `job_retry_required`, `unknown_job` |
| `.../recover` | `{"choice":"previous"}` or `"current"` ([recover](going-back.md#recover)) |
| `.../goback` | `{"request":"<request_id>"}`, optional `"pause_auto_deploy": false` ([go back](going-back.md#go-back-to-this-version)) |

**Failed jobs and unready containers:** `[brine] output …` lines name each one,
why it failed and the [last lines it wrote](deploying.md#when-something-goes-wrong).
They are read for that answer only and can hold anything the container logged.

**Take-over:** to confirm [existing volumes](deploying.md#existing-volumes-and-containers),
add `"take_over_volumes":[…]` with exactly the names in the refusal to `/up`,
`/update/pull`, `/update`, `/job`, `/goback`, `/restore-data` or `/accept-data`
(send it to both update calls). A changed or unreadable list is refused, and
`take_over_not_needed` means nothing is left to take over.

**Plan:** `GET .../plan` returns `{"target":"host","host":…,"action":"up","plan":{…}}`,
also for Brine's own host (host `local`). It saves nothing. `imports` in it are the
files the recipe imports, or `importsUnknown` is true when they could not be listed.

### Plan, then apply

`POST .../plan` plans a deploy and saves it, as **Plan** on the stack's page does. It
replaces a plan that was not applied. It returns `request_id` (absent when there is
nothing to change), `up_to_date`, `rollback` (whether a failure puts the previous
containers back) and `plan`.

`POST .../apply` with `{"request":"<request_id>"}` sends that plan, or the one of
`.../update/pull`, and answers `202` without waiting for the end. It is refused with
`409` when a newer plan replaced it or it was sent before (`review_replaced`), and when
the files or variables it was made from changed (`files_changed`, `bindings_changed`).

`GET .../requests/{id}` says what became of it: `state` is `planned`, `running`,
`unconfirmed` (the host has not said; it is asked at every read) or `ended`, then with
`outcome` (`success`, `failure`, `unknown`) and `reason`, `note`, `jobs`, `snapshots`,
`checks` and `output`. Also `action`, `actor`, `planned_at` and `sent_at`.
`GET .../requests` lists the last 20 that were sent, newest first.

`GET .../updates` says whether [newer images](deploying.md#newer-images) exist:
`enabled`, `known`, `checked_at`, `note` and `services` (`service`, `image`,
`state` of `available`, `current`, `pin_outdated`, `cannot_tell` or
`not_running`, `reason`, `digest`, `checked_at`, `since`). `pin_outdated` means
the recipe's digest has to be edited: an update does not fetch `digest`.
`known: false` does not mean up to date. A service with a version tag also has
`versions` ([later versions](deploying.md#later-versions)): `state`, `reason`,
`newer` (`step`, `tag`, `digest`), `release_notes` and `checked_at`. No
`versions` does not mean there is
none. `POST .../updates` checks now and answers the same.

`GET .../update-rule` answers the stack's [rule](deploying.md#updates-by-themselves):
`rule` (`null` when off, else `steps` of `same`, `patch`, `minor`, `days` of `mon`
to `sun`, `from`, `until`, `zone`, and `wait_days`, `null` for as in Settings),
`default_wait_days`, `tags` (`service`, `tag` and the `steps` it can take, as last
deployed), `waiting` ([versions too new](deploying.md#waiting-before-a-new-version):
`service`, `step`, `image`, `since` (first seen), `until`), `idle` (why it does nothing now),
`unavailable` (why none can be set) and `refusals` (`reason`, `why`, `step`,
`service`, `from`, `to`, `at`). `PUT` with the fields of `rule` sets it and
`DELETE` turns it off; both need an owner's browser session.

## Saved data

With the role of a teardown ([snapshots](snapshots.md)).

```text
GET  /api/stacks/{host}/{name}/snapshots      image_missing: the image is gone
POST /api/stacks/{host}/{name}/restore-data   {"service":"db","snapshot":"<id>","confirm":"<stack>"}
POST /api/stacks/{host}/{name}/accept-data    {"services":["db"],"confirm":"<stack>"}
```

- `restore-data` takes `"restore_unrecorded":true` for snapshots Brine has no
  record of, and `"pause_auto_deploy":false` to leave Git auto-deploy on.
- `accept-data` uses the data as it is. Add `"may_be_writing":true` when the
  command is not known to have stopped (else `restore_may_still_be_writing`), and
  `"start_fresh":true` for data you deleted. It works as the first call on a
  remade stack; data only the host knows about counts as possibly being written.

## Delete

`DELETE /api/stacks/{host}/{name}`. On Brine's own host it answers `409` while a container
of the stack remains, and an error when that cannot be read. Say what happens to them:

- `{"remove_containers": true}` removes them first. Add `"confirm":"<stack name>"`
  to allow removal by label when the project cannot be used (answers `200`, not `204`).
- `{"keep_containers": true}` leaves them as they are, without a stack.

`"remove_secret_files": true` also removes the secret files Brine wrote, or
answers `502` and keeps the stack. On a
paired host it deletes only Brine's record, or answers `409` with the reason. An
invalid body is `400` and changes nothing.

## Git push

`GET .../git/push` lists `files`, `commits`, `arrived`, `secrets` and a `token`.
`POST` it with `{"token":"…","message":"…"}`; the message is optional (default
`chore: update stack via brine`), the body at most 64 KiB. Not for read-only
stacks.

## Catalog

| Route | Does |
|---|---|
| `GET /api/catalog` | The [apps](catalog.md) with their inputs, and what could not be read |
| `POST /api/catalog/stacks` | `{"source","app","name","host"?,"values"?}` makes a stack: `201` with `name` and `secrets_needed`, or `400` with `problems`. `values` is input name to text; a secret is refused. Nothing is deployed. Owner only |
| `GET /api/stacks/{host}/{name}/recipe` | Whether the app a stack was made from has a [newer recipe](catalog.md#a-newer-recipe): `state` is `none`, `unavailable`, `current`, `newer`, `skipped` or `unknown`, with `refused`, `difference`, `conflicts` and `new_inputs`. Accepting is in the browser. Owner only |

## Containers and images

These act on Brine's own host; add `?host=<id>` (from **Hosts**) for a paired host.
Owner only; the metrics key gets `403`.

| Route | Does |
|---|---|
| `GET /api/containers`, `/{id}`, `/{id}/logs` | List, inspect, log stream (SSE) |
| `POST /api/containers/{id}/start`, `/stop`, `/restart` | On a Dill-managed container these run Dill for its service; `/stop?emergency=true` goes straight to the engine. On a paired host only `start` and `restart` run Dill (for a stack deployed there) and only an emergency stop is sent; otherwise `409` |
| `GET /api/images`, `POST /api/images/pull`, `DELETE /api/images/{id}` | `?force=true` removes an image in use (not on a Podman host); `?kept=true` removes a [kept](going-back.md#kept-images) one |
| `GET /api/disk-usage` | [Disk usage](containers.md#disk-usage), slow on a big engine. A number the engine did not report is absent. `nothing_removable` says why no image can go. Any role may read it |
| `POST /api/images/remove-unused` | `{"review":"<review>","images":["<id>",…]}`, at most 500, from that answer; a `review` serves once, for 15 minutes (`409` after). Owner only. Answers each image's `outcome`: `removed`, `in_use`, `kept` (with `reason`) or `unknown` |

- A host read waits 5 seconds (`504` timeout, `503` disconnected, `502` engine
  down). A change on a read-only host is `403`, on a disconnected one `503`, with
  nothing sent.
- `killed` says why a container that ended with exit code 137 was killed: `stop` or
  `out_of_memory`. It is absent when
  [that is not known](containers.md#stopped-crashed-or-killed).
- The lists of containers, a stack's too, give `restart_count`, how often the
  engine started one again. It is absent when that was not read, which is not
  zero.
- An unconfirmed change is `202` with `"status":"unknown"`. Check the host before
  retrying.
- A pull with `?host=` accepts `registry`, `registry_user` and
  `registry_password` (all or none, not Docker Hub), used once and not stored.
  Without `?host=` no credentials are accepted.

## Needs attention

`GET /api/attention` is what the **Needs attention** page shows, as JSON, from
what Brine has already read: it asks no host.

```json
{
  "all_clear": false,
  "findings": [{
    "kind": "deploy_failed",
    "severity": "err",
    "word": "Deploy failed, nothing changed",
    "reason": "Pull access denied. Sent by admin to nas.",
    "about": {"name": "web", "host": "local", "host_name": "nas", "stack": "local/web", "stack_id": "web"},
    "since": "2026-12-28T17:04:05Z",
    "since_is": "happened"
  }],
  "others": [],
  "not_judged": [{"source": "disk", "host": "local", "host_name": "nas", "why": "not read"}]
}
```

- `findings` are the worst first, in the page's order. `severity` is `err`,
  `unknown` or `warn`; `kind` is a fixed word, `word` and `reason` are for people.
  `about` has what applies of `name`, `host`, `host_name`, `stack` (`host/name`),
  `stack_id`, `project`, `service`, `container` and `job`.
- `since` is absent where it is not known. `since_is` says what the time is of. A
  container that ended has the engine's own words in `ended`.
- `others` are containers with a problem that are in none of Brine's stacks.
- **An empty `findings` does not say that all is well.** `not_judged` names what
  nothing is said of: `why` is `could not be read`, `not read`, `not visible to
  this account` or `not visible to this token`. `all_clear` is `true` only when
  `findings` and `not_judged` are both empty. What is switched off is not listed.

| Who | Gets |
|---|---|
| Owner | All of it |
| Deployer, viewer | All but the incoming triggers, the audit log, Brine's own backup, outgoing webhooks, alert destinations, drafts, people waiting for a role and the switches |
| [Limited token](security.md#limited-tokens) | Its stacks' findings only, with no `others`. What a host or Git said, and where a stack is moving to, is replaced by a fixed sentence |
| [Agent](security.md#agents) | `403`: it has `GET /api/agent/attention`, the same as a limited token gets |
| Metrics key | `403` |

## Others

| Route | Does |
|---|---|
| `POST /api/compose` | `{"compose","name","running","project","folder","env_files"}` (`env_files` is name to text) gives `{"recipe","variables","secrets","notes","volumes","project","folders","env_files"}`, or `422` with `problems` and `env_files`. `compose` may be [Quadlet files](../dill/docs/move-from-quadlet.md), each under a `# name` line; `folder` is then theirs, and `stop` is the command for a running app's units. [Stores nothing](deploying.md#start-from-a-compose-file). With `{"name","host","project"}` instead of `compose`, it reads a [running project](deploying.md#bring-in-a-running-app) (`local` is Brine's own host) and adds `blockers`. `services` (names) reads [part of it](deploying.md#part-of-an-app); `shared` then lists `{"kind","name","text","by_compose"}`, and a part that cannot be split is refused |
| `POST /api/stacks` with `compose` | `{"name","compose":{the body above, without name},"pkl_content"?}` creates the stack with the env files' values as its variables, or nothing |
| `GET/POST /api/recipes`, `GET/PUT/PATCH/DELETE /api/recipes/{slug}` | [Snippets](recipes.md) |
| `/api/runs` | [Runs](runs.md#api) over several stacks |
| `/api/groups` | [Groups](groups.md#api) of stacks |
| `GET/POST /api/backup` | [Back up Brine](control-plane-recovery.md) |
| `GET/POST /api/metrics-history/clear` | [Clear history](metrics.md#metrics-history) |
| `GET /api/webhooks/requests?unresolved=1` | [Unresolved requests](webhooks.md#unknown-and-unresolved-requests) |
| `GET /api/alerts` | [Alert destinations](alerts.md), without keys |

## Agents

For a token with the role [Agent](security.md#agents) only; every other
credential gets `403`. The MCP server at `/mcp` does the same.

| Route | Does |
|---|---|
| `GET /api/agent/attention` | What [needs attention](#needs-attention) on the token's stacks |
| `GET /api/agent/stacks` | The token's stacks |
| `GET /api/agent/stacks/{host}/{name}` | Files, names of variables, containers, waiting drafts and `source_digest` |
| `GET /api/agent/stacks/{host}/{name}/logs?container=&lines=` | The last 1 to 500 lines, at most 64 KiB, as `untrusted_lines`. Needs the token's right to logs |
| `POST /api/agent/check` | Checks `{"host","stack","files","new"?,"source_digest"?}` and saves nothing |
| `GET/POST /api/agent/drafts` | List, or save one: the same body with an optional `note`. Answers its `id` and the `review` address |
| `GET/PUT/DELETE /api/agent/drafts/{id}` | Read, replace or discard. Only the token that saved it changes it |
| `POST /api/agent/drafts/{id}/plan` | What deploying it would change. It cannot be applied |

- Without the token's right to variables' values, a check runs with stand-ins and
  its `note` says so, and a draft that reads variables is not planned: `planned` is
  false and `refused` says why. A plan leaves a field's old value out, except for
  images and ports.
- `files` is name to text. They are written over the stack's files; the others
  stay. `409` means the source changed: read the stack again.
- A draft has at most 32 files, 512 KiB and a 1000-byte note. 20 wait for each
  token, 10 for each stack, 100 in all.
- A token makes 60 calls at once, then one a second; a check or plan counts as
  five, one at a time. Tokens without the right to values have 20 plans an hour of
  each stack together. Past that it gets `429`.
