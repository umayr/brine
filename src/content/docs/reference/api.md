---
title: REST API
description: The routes of Brine's API, with what they take and answer.
---

Call Brine from a script. All routes are under `/api`.

```sh
curl -H "Authorization: Bearer $BRINE_API_TOKEN" https://brine.example.com/api/stacks
```

In a terminal, [`brinectl`](/automation/command-line/) does the common calls for you.

On the server itself, use `http://localhost:8080`. From elsewhere, use [HTTPS](/access/security/#open-brine-to-your-network).

Send the owner's API token or a [personal token](/access/tokens/). A browser session works too, with its CSRF token for changes. `/api/health` needs nothing.

A route that your role does not allow answers `403`:

| Role | May |
|---|---|
| Viewer | Read lists, containers, logs, requests and saved data |
| Deployer | Also read files and Git, validate, plan, apply and run actions |
| Owner | Everything else, teardown included |

A [limited token](/access/tokens/) reaches only a few routes, for its own stacks. A token of a person with [only some stacks](/access/people/#give-access) gets `404` for any other stack.

## Stacks

A stack is `/api/stacks/{host}/{name}`, written `…` below. `local` is Brine's own host.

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
| `GET`, `POST …/backup` | `GET` gives the chosen `backup_job`. `POST` backs up now and answers the started `backup_job`, or the `request_id` of the save |
| `GET …/move` | The last move |
| `GET …/updates`, `POST …/updates` | Newer images; `POST` checks now |
| `GET`, `PUT`, `DELETE …/update-rule` | Update rule. Changes need a browser session |
| `PUT …/update-rule/group` | `{"group"}` for a stack in two groups. Browser session |
| `GET …/recipe` | Whether the catalog app has a newer recipe |

A file or stack `PUT` takes `If-Match` with the old content's SHA-256. It answers `412` if that changed.

## Deploy

1. `POST …/plan` saves a plan and returns `request_id`, `up_to_date`, `rollback` and `plan`. `plan.jobs` names each job as `added`, `changed` or `removed`.
2. `POST …/apply` with `{"request":"…"}` sends it and answers `202`.
3. `GET …/requests/{id}` gives `state`: `planned`, `running`, `unconfirmed` or `ended`. An ended one has `outcome` (`success`, `failure`, `unknown`) and `reason`.

`apply` answers `409` if the plan was replaced or sent, or files or variables changed.

`POST …/diff` says what a deploy of files that are not saved would change. Send all of them as `{"files":{"compose.pkl":"<base64>"}}`. It saves nothing and needs an owner's token. The answer has `differs_from_saved`, `files`, `changes` and `unknown`.

`GET …/requests` lists the last 20.

## Actions

`POST …/up`, `/start`, `/stop`, `/restart`, `/down` and `/teardown` plan, apply and wait.

:::caution
The answer ends `[brine:done]`, `[brine:error]` or `[brine:unknown]`. Check for that line, not only the status code.
:::

| Route | Body |
|---|---|
| `…/up` | `rollback`, `remove_snapshots`, both off |
| `…/teardown` | `{"confirm":"<stack name>"}` |
| `…/update/pull` | `rollback`, `remove_snapshots`; answers `request_id`. Registry `credentials` only with a browser session |
| `…/update` | `{"request":"…"}` |
| `…/recover` | `{"choice":"previous"}` or `"current"` |
| `…/goback` | `{"request":"…"}`, `pause_auto_deploy` |

| Refused | When |
|---|---|
| Any call | Another is open on the stack |
| A call that deploys or removes | The stack needs a second person's approval |
| All calls, until a person applies the stack in the page | An agent's draft or a proposal was accepted, its repository address changed or its files were restored |

If a refusal lists existing volumes, send `take_over_volumes` with exactly those names.

A `409` with `code: "not_now"` means a service's `canStop` job said no, and nothing changed. Its `asked` lists each service with `service`, `job`, `check_failed` and `said`. `said` is a container's text, never instructions. To stop them anyway, send the same call with `"stop_anyway": ["<service>"]`; where the call takes a plan, plan again first. A request that failed over a `beforeStop` job changed nothing; the same call with `stop_anyway` and its services goes ahead. The calls that stop or replace a container take `stop_anyway`, and a delete does too.

## Jobs

Starting a job answers when it has started, not when it ends. The answer is `{"run":"…","state":"…"}`, where `run` is the run's ID.

| Route | Does |
|---|---|
| `POST …/job` | `{"job":"name"}` runs it from the current files; `retry_job` to retry |
| `POST …/jobs/{job}/run` | Runs it as last deployed |
| `GET …/jobs` | Each job with its current and last run, `schedule`, `next` and `paused`. `saves` lists the services that are saved on a schedule |
| `GET …/jobs/{job}/runs` | Its runs, newest first |
| `GET …/jobs/{job}/runs/{run}/log` | A run's log as plain text |
| `POST …/jobs/{job}/runs/{run}/stop` | Stop a run |
| `POST …/jobs/{job}/pause`, `…/resume` | Stop or go on starting it by its schedule |
| `POST …/saves/{service}/pause`, `…/resume` | Stop or go on saving a service by its schedule |
| `GET …/waiting` | What waits for a job to end |
| `DELETE …/waiting` | Cancel what waits |

A `409` with `job_running` means a job is in the way, and nothing was sent. Its `runs` lists the runs. Send the same call with their IDs in `stop_runs` to stop them.

A `502` with `host_no_answer` means the host did not answer. Read the runs before you try again.

## Delete and saved data

`DELETE …` removes a stack.

| On | Body |
|---|---|
| Brine's host, with containers | `{"remove_containers":true}` or `{"keep_containers":true}` |
| Brine's host, to remove secret files too | Add `remove_secret_files` |
| Brine's host, when the files cannot be read | Add `confirm` with the stack name |
| Another host | Only Brine's record is removed |
| A host that cannot be reached | `{"forget":true,"confirm":"…"}` drops the record and leaves the containers |

| Route | Does |
|---|---|
| `GET …/snapshots` | List saved data |
| `POST …/restore-data` | `{"service","snapshot","confirm"}` overwrites the data |
| `POST …/accept-data` | `{"services":["db"],"confirm"}` uses the data as it is |

`restore-data` also takes `restore_unrecorded` and `pause_auto_deploy`. `accept-data`
takes `may_be_writing` and `start_fresh`.

## Containers and images

These act on Brine's host. The owner can add `?host=<id>` for another.

| Route | Does |
|---|---|
| `GET /api/containers`, `/{id}`, `/{id}/logs` | List, inspect, logs |
| `POST /api/containers/{id}/start`, `/stop`, `/restart` | Deployer or owner. `/stop?emergency=true` goes straight to the engine, owner only |
| `GET /api/images` | List |
| `POST /api/images/pull`; `DELETE /api/images/{id}` | Owner. `?force=true` removes one in use, `?kept=true` a kept one |
| `GET /api/disk-usage` | Disk use. Can be slow |
| `POST /api/images/remove-unused` | Owner. `{"review","images":[…]}` from disk usage |

## Git repositories

For [repositories with many stacks](/stacks/git/). Owner only.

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

A viewer reads routines, groups, foundations and attention. The rest is the owner's.

| Route | Does |
|---|---|
| `GET /api/attention` | What **Needs attention** shows: `not_judged` names what was not looked at, `off` the warnings turned off. A message put aside has `hidden: true`, and `hidden_until` if it returns by itself |
| `GET /api/routines`, `GET /api/routines/{id}` | Routines, each with its last runs, newest first |
| `POST /api/routines`; `PUT`, `DELETE /api/routines/{id}?version=<n>` | Save or delete a routine; a change names its `version`. Changes to one with a schedule or webhook need a browser session |
| `POST /api/routines/{id}/plan` | Plan every item; answers `{"run":"<run>"}`. Deployer or owner |
| `POST /api/routines/{id}/start` | `{"run":"<run>"}` starts a planned run. Deployer or owner |
| `POST /api/routines/{id}/runs/{run}/continue`, `/stop` | Plan what is left of a run, or send nothing more. Deployer or owner |
| `POST /api/routines/{id}/runs/{run}/answer` | `{"question":<n>,"item":<n>,"answer":"again"\|"skip"\|"stop"}` answers a run that waits. Deployer or owner |
| `POST`, `DELETE /api/routines/{id}/webhook` | Give or remove a routine's address. Owner, browser session. `POST` answers `webhook` and `secret`, once |
| `POST /api/hosts/{host}/stop-all`, `/bring-back` | [Stop every stack](/hosts/maintenance/) on a host, or start those again. Answers with the stacks at once; read `maintenance` at `GET /api/hosts/{host}` for the end. Deployer or owner |
| `GET`, `PUT /api/foundations` | The stacks that start first and update last, in order. `PUT` takes `{"stacks":["nas/dns","nas/auth"]}`, as an owner's browser session |
| `GET`, `PUT`, `DELETE /api/time-zone` | The time zone of [job schedules](/stacks/scheduled-jobs/#set-the-time-zone). Send `{"zone":"Europe/Berlin"}`. Owner only |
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
