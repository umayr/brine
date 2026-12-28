# Runs

A run is one action over several stacks, in an order: **deploy**, **update**,
**restart**, **stop**, **start** or **back up**. A stop goes through the list from
the last stack to the first. The stacks can be on different hosts. A
[group](groups.md) can fill in the list. Start it by hand or give it a
daily time. Find them under **Runs** in the menu next to Settings
(**More** on a phone).

Each step is an ordinary request of its stack, with the same checks, approval,
audit and History as if you made it on the stack's page. The run keeps only the
order and each step's request.

Stacks go one after the other. There is no way to run some side by side.

## Set up

**New run**: a name, an action, the stacks you tick, ordered with the arrows, and
optionally a daily time with its IANA time zone. Only an owner saves, edits or deletes a
run, and only signed in with a browser session if it has, or had, a schedule.

Brine keeps 20 runs of up to 50 stacks, and the last 10 times each was planned
or run. If `runs.json` in the data folder cannot be read, no run is listed,
saved or started.

## By hand

1. **Plan run** plans every stack and shows the steps. Nothing is changed, but
   an update pulls its images. A stack with nothing newer is **Up to date** and
   gets nothing.
2. If any stack is refused, the run cannot be started.
3. **Run** applies each plan in turn. A step whose files, secret
   bindings or backup job changed since the plan is refused.

Only the person who planned can start. A step that needs a second person stops
the run: apply that stack on its own page.

An update rolls back a failed step where the host can. It deletes no expired
snapshot and removes no service; do those on the stack's page.

## Stopped stacks

An **update** run leaves a stopped stack stopped. A stack whose containers are all
stopped, or that has none, is **Skipped** in the plan and in the finished run,
whether started by hand or on a schedule. It keeps its old version until you press
**Update** on its page.

The containers are read at the plan and again right before the stack's turn. A
stack skipped in the plan stays skipped: plan again to update it. One whose
containers cannot be read is refused, which stops the run. A crashed stack is not
a stopped one: it is updated, and the run says that it had crashed.

The same holds for a [group](groups.md#run-a-group)'s run and for
[updates by themselves](deploying.md#updates-by-themselves). Other actions are not
affected.

## On a schedule

A scheduled run follows [the rules of a schedule](webhooks.md#schedules) for
each stack: what such a schedule may not do, the run may not either, and it
needs webhooks enabled. A stack that moved to another target since the run was
saved is refused. A **back up** step needs the stack's
[backup schedule](stack-backups.md) to be on; the run is an extra backup. By hand
or on a schedule, a stack whose file no longer has that job is refused.

A time up to an hour late still starts. Past that, or while the run is still
working, it is recorded as **Skipped** and sends `schedule.skipped` for each
stack.

## When a step does not succeed

A step that fails, is refused, waits for a second person or ends unknown stops
the run. Later stacks are **Not run**, and nothing is rolled back in the stacks
done before. Alerts and events are those of the stack's own request.

Each step checks that whoever started the run still may: signing out, losing
the role or revoking the token stops it.

If Brine restarts in the middle, the run is **Interrupted** and never goes on by
itself. The step in flight takes its outcome from its request; a scheduled one
still queued can start within the hour. Make a new run for the rest.

## What it costs

A scheduler wakes once a minute and reads only what is in memory. A run that is
working reads Brine's own database, at most every 200 ms at first and then every
5 seconds. Its page asks Brine every 3 seconds only while it is open, visible and
the run is working.

## API

| Route | Does |
|---|---|
| `GET /api/runs`, `/{id}` | List or read, with their executions |
| `POST /api/runs`, `PUT /api/runs/{id}` | Save `{"name","action":"deploy\|update\|restart\|stop\|start\|backup","stacks":["host/name"],"at"?,"zone"?,"version"}`; `version` is the run's, for `PUT` |
| `DELETE /api/runs/{id}?version=N` | Delete |
| `POST /api/runs/{id}/plan` | `202` with `{"execution":"…"}`; read the run until it is `planned` |
| `POST /api/runs/{id}/start` | `{"execution":"…"}` |

A viewer reads, a deployer plans and starts, an owner saves and deletes.
