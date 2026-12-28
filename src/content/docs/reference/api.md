---
title: REST API
description: The routes of Brine's API, with what they take and answer.
---

Here are the routes you can call from a script. All are under `/api`.

```sh
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://192.168.1.10:8080/api/stacks
```

Send the owner's API token or a [personal token](/access/tokens/); its role can refuse a
route with `403`. A signed-in browser session works too, with its CSRF token for changes.
`/api/health` needs nothing.

## Stacks

A stack is `/api/stacks/{host}/{name}`. `local` is Brine's own host. Below, `…` stands for
that address.

| Route | Does |
|---|---|
| `GET /api/stacks`, `POST /api/stacks` | List; create with `{"name","pkl_content","host"?}` |
| `POST /api/stacks/git` | `{"name","host"?,"git":{"url","branch","folder"?,"submodules"?},"entrypoint":"compose.pkl"}` |
| `GET`, `PUT`, `DELETE …` | Read, write, delete |
| `GET …/validate`, `…/plan`, `…/containers` | Read. This `plan` saves nothing |
| `GET …/containers/{container}/logs?tail=100&follow=true` | Logs as events |
| `GET …/files`; `GET`, `PUT`, `DELETE …/files/{file}`; `POST …/entrypoint` | Stack files. `PUT` takes `{"content"}` |
| `GET …/versions`, `…/versions/{number}` | Earlier versions of the files |
| `GET`, `PATCH …/git`; `POST …/git/pull` | Git source |
| `GET`, `POST …/git/push` | `GET` gives a `token`; `POST {"token","message"?}` pushes |
| `PUT …/auto-rollback` | `{"auto_rollback":true}` |
| `GET`, `POST …/backup` | Backups |
| `GET …/move` | The last move |
| `GET …/updates`, `POST …/updates` | Newer images; `POST` checks now |
| `GET`, `PUT`, `DELETE …/update-rule` | Update rule; changes need a browser session |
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

A call is refused while another is open, on a stack that waits for a second person, and on
a stack whose files an agent wrote, or that changed address or were restored, until a
person applies it in the page. If a refusal lists existing volumes, send `take_over_volumes`
with exactly those names.

## Delete and saved data

`DELETE …` takes one of `{"remove_containers":true}` or `{"keep_containers":true}` on
Brine's own host. `remove_secret_files` also removes secret files. `confirm` with the stack
name is needed when the files cannot be read. On another host only Brine's record is
removed. `{"forget":true,"confirm":"…"}` drops the record of a stack on a host that cannot
be reached, and leaves its containers.

| Route | Does |
|---|---|
| `GET …/snapshots` | List saved data |
| `POST …/restore-data` | `{"service","snapshot","confirm"}` overwrites the data |
| `POST …/accept-data` | `{"services":["db"],"confirm"}` uses the data as it is |

`restore-data` also takes `restore_unrecorded` and `pause_auto_deploy`. `accept-data`
takes `may_be_writing` and `start_fresh`.

## Containers, images and others

These act on Brine's own host; add `?host=<id>` for another. A viewer may read, a deployer
may start, stop and restart, and the rest is the owner's.

| Route | Does |
|---|---|
| `GET /api/containers`, `/{id}`, `/{id}/logs` | List, inspect, logs |
| `POST /api/containers/{id}/start`, `/stop`, `/restart` | `/stop?emergency=true` goes straight to the engine |
| `GET /api/images`; `POST /api/images/pull`; `DELETE /api/images/{id}` | `?force=true` removes one in use, `?kept=true` a kept one |
| `GET /api/disk-usage` | Disk use; can be slow |
| `POST /api/images/remove-unused` | `{"review","images":[…]}` from disk usage |
| `GET /api/catalog`; `POST /api/catalog/stacks` | Apps; make a stack `{"source","app","name","values"?}` |
| `POST /api/compose` | Convert Compose or Quadlet text, or read a running project. Stores nothing |
| `GET`, `POST /api/recipes`; `…/{slug}` | Building blocks |
| `/api/repositories`, `…/{id}/sync`, `…/{id}/stacks` | Git repositories with many stacks. Owner |
| `/api/runs`, `/api/groups` | Runs and groups |
| `GET`, `POST /api/backup` | Back up Brine |
| `GET`, `POST /api/metrics-history/clear` | Clear host charts |
| `GET /api/webhooks/requests?unresolved=1` | Unresolved requests |
| `GET /api/alerts` | Alert destinations, without keys |
| `/api/agent/…` | For tokens with the [Agent role](/automation/coding-agents/) only |

An unconfirmed change answers `202` with `"status":"unknown"`. Check the host before you
try again.
