---
title: REST API
description: The routes of Brine's API, with what they take and answer.
---

Call Brine from a script. All routes are under `/api`.

```sh
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://192.168.1.10:8080/api/stacks
```

Send the owner's API token or a [personal token](/access/tokens/). A signed-in browser
session works too, with its CSRF token for changes. `/api/health` needs nothing.

A route your token's role does not allow answers `403`:

| Role | May |
|---|---|
| Viewer | Read lists, containers, logs, requests and saved data |
| Deployer | Also read files and Git, validate, plan, apply and run actions |
| Owner | Everything else, teardown included |

A [limited token](/access/tokens/) reaches only a few of these routes, for its own stacks.

## Stacks

A stack is `/api/stacks/{host}/{name}`. `local` is Brine's own host. Below, `…` stands for
that address.

| Route | Does |
|---|---|
| `GET /api/stacks`, `POST /api/stacks` | List; create with `{"name","pkl_content","host"?}` |
| `POST /api/stacks/git` | `{"name","host"?,"git":{"url","branch"?,"folder"?,"submodules"?},"entrypoint"?}` |
| `GET`, `PUT`, `DELETE …` | Read, write, delete |
| `GET …/validate`, `…/plan`, `…/containers` | Read. This `plan` saves nothing |
| `GET …/containers/{container}/logs?tail=100&follow=true` | Logs as events |
| `GET …/files`; `GET`, `PUT`, `DELETE …/files/{file}`; `POST …/entrypoint` | Stack files. `PUT` takes `{"content"}` |
| `GET …/versions`, `…/versions/{number}` | Earlier versions of the files |
| `GET`, `PATCH …/git`; `POST …/git/pull` | Git source |
| `GET`, `POST …/git/push` | `GET` gives a `token`; `POST {"token","message"?}` pushes |
| `PUT …/auto-rollback` | `{"auto_rollback":true}` |
| `GET`, `POST …/backup` | Backups. `POST` needs a browser session |
| `GET …/move` | The last move |
| `GET …/updates`, `POST …/updates` | Newer images; `POST` checks now |
| `GET`, `PUT`, `DELETE …/update-rule` | Update rule. Changes need a browser session |
| `PUT …/update-rule/group` | `{"group"}` for a stack in two groups. Browser session |
| `GET …/recipe` | Whether the catalog app has a newer recipe |

A file or stack `PUT` takes `If-Match` with the SHA-256 of the old content and answers
`412` if it changed.

## Deploy

1. `POST …/plan` saves a plan and returns `request_id`, `up_to_date`, `rollback` and
   `plan`.
2. `POST …/apply` with `{"request":"…"}` sends it and answers `202`. It answers `409` if
   the plan was replaced or sent, or files or variables changed.
3. `GET …/requests/{id}` gives `state` (`planned`, `running`, `unconfirmed`, `ended`) and,
   when ended, `outcome` (`success`, `failure`, `unknown`) and `reason`.

`GET …/requests` lists the last 20.

## Actions

These plan and apply in one call and wait: `POST …/up`, `/start`, `/stop`, `/restart`,
`/down`, `/teardown`. The answer ends `[brine:done]`, `[brine:error]` or
`[brine:unknown]`. Check for that line, not only the status code.

| Route | Body |
|---|---|
| `…/up` | `rollback`, `remove_snapshots`, both off |
| `…/teardown` | `{"confirm":"<stack name>"}` |
| `…/update/pull` | `rollback`, `remove_snapshots`; answers `request_id`. Registry `credentials` only with a browser session |
| `…/update` | `{"request":"…"}` |
| `…/job` | `{"job":"name"}`, `retry_job` to retry |
| `…/recover` | `{"choice":"previous"}` or `"current"` |
| `…/goback` | `{"request":"…"}`, `pause_auto_deploy` |

A call is refused while another is open on the stack. A call that deploys or removes is
also refused where the stack needs a second person's approval.

All calls are refused until a person applies the stack in the page, if an agent wrote its
files, its repository address changed or its files were restored.

If a refusal lists existing volumes, send `take_over_volumes` with exactly those names.

## Delete and saved data

`DELETE …` removes a stack. On Brine's own host, a stack with containers needs one of
`{"remove_containers":true}` or `{"keep_containers":true}`. Add `remove_secret_files` to
remove its secret files too, and `confirm` with the stack name when its files cannot be
read.

On another host only Brine's record is removed. `{"forget":true,"confirm":"…"}` drops the
record of a stack on a host that cannot be reached, and leaves its containers.

| Route | Does |
|---|---|
| `GET …/snapshots` | List saved data |
| `POST …/restore-data` | `{"service","snapshot","confirm"}` overwrites the data |
| `POST …/accept-data` | `{"services":["db"],"confirm"}` uses the data as it is |

`restore-data` also takes `restore_unrecorded` and `pause_auto_deploy`. `accept-data`
takes `may_be_writing` and `start_fresh`.

## Containers and images

These act on Brine's own host. The owner can add `?host=<id>` for another host.

| Route | Does |
|---|---|
| `GET /api/containers`, `/{id}`, `/{id}/logs` | List, inspect, logs |
| `POST /api/containers/{id}/start`, `/stop`, `/restart` | Deployer or owner. `/stop?emergency=true` goes straight to the engine, owner only |
| `GET /api/images` | List |
| `POST /api/images/pull`; `DELETE /api/images/{id}` | Owner. `?force=true` removes one in use, `?kept=true` a kept one |
| `GET /api/disk-usage` | Disk use. Can be slow |
| `POST /api/images/remove-unused` | Owner. `{"review","images":[…]}` from disk usage |

## Git repositories

All are the owner's. They are for [repositories with many stacks](/stacks/git/).

| Route | Does |
|---|---|
| `GET`, `POST /api/repositories` | List; connect with `{"url",…}` |
| `GET`, `DELETE /api/repositories/{id}` | Its folders; remove it |
| `POST /api/repositories/{id}/sync`, `/stacks` | Fetch now; add stacks from folders |
| `POST /api/repositories/{id}/place/review`, `/place` | Review, then change its address, branch or folder |
| `GET`, `POST /api/repositories/{id}/switch` | Compare a stack with a folder, then switch it |
| `PUT /api/repositories/{id}/changes` | Allow changes from Brine. Browser session only |
| `GET`, `DELETE …/change` | A stack's change that waits for a push; discard it |
| `PUT`, `DELETE …/change/files/{file}` | Add a file, or its deletion, to the change |
| `POST …/change/push`, `…/change/keep` | Push the change; keep it over a conflict |

## Webhooks

The owner reads these with a token. Every change needs a browser session.

| Route | Does |
|---|---|
| `GET /api/webhooks` | Outgoing and incoming webhooks and recent deliveries |
| `GET /api/webhooks/deliveries/{id}/attempts` | Attempts of one delivery |
| `POST /api/webhooks/deliveries/{id}/redeliver` | Send it again |
| `GET /api/webhooks/requests?unresolved=1` | Unresolved requests |
| `POST /api/webhooks/requests/{id}/resolve` | Settle one |
| `POST /api/webhooks/endpoints`; `PUT`, `DELETE …/endpoints/{id}` | Save or remove an outgoing webhook |
| `POST /api/webhooks/endpoints/{id}/test`, `/rotate` | Test it; new key |
| `POST /api/webhooks/triggers`; `PUT`, `DELETE …/triggers/{id}` | Save or remove an incoming webhook |
| `POST /api/webhooks/triggers/{id}/rotate` | New key |

## Others

Runs and groups are read by a viewer. The rest here is the owner's.

| Route | Does |
|---|---|
| `GET /api/runs`, `/{id}` | Runs |
| `POST /api/runs`; `PUT`, `DELETE /api/runs/{id}` | Save or delete a run. One with a schedule needs a browser session |
| `POST /api/runs/{id}/plan`, `/start` | Deployer or owner |
| `GET /api/groups`; `POST /api/groups`; `PUT`, `DELETE /api/groups/{id}` | Groups. Changes need a browser session |
| `GET /api/catalog`; `POST /api/catalog/stacks` | Apps; make a stack `{"source","app","name","values"?}` |
| `POST /api/compose` | Convert Compose or Quadlet text, or read a running project. Stores nothing |
| `GET`, `POST /api/recipes`; `GET`, `PUT`, `PATCH`, `DELETE /api/recipes/{slug}` | Building blocks |
| `GET`, `POST /api/backup` | Back up Brine |
| `GET`, `POST /api/metrics-history/clear` | Clear host charts |
| `GET /api/alerts` | Alert destinations, without keys |
| `/api/agent/…` | For tokens with the [Agent role](/automation/coding-agents/) only |

An unconfirmed change answers `202` with `"status":"unknown"`. Check the host before you
try again.
