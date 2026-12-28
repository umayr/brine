# Versions of a stack's files

Brine keeps a version of a workspace stack's files with every save: from the
browser, the API, an agent's draft you accept, a newer catalog app and an update
rule. Creating a stack keeps its first one. A stack that was there before gets
its first with its next save or plan.

- **What a version holds:** the stack's own files and which one is the
  entrypoint. Not its variables, secrets, volumes, databases or what containers
  write beside the files.
- **Changed outside Brine:** what differs from the last version is kept before
  the next save, plan or restore writes or reads anything.
- **Git stacks** have none. Their history is in the [repository](git.md).
- **It never blocks a save.** If a version cannot be kept, the save stands, the
  reason is in the log, and **History** says the files are not a version yet.

## History

A stack's **History** tab lists versions and
[requests](deploying.md#history) by time. A version says who saved it, how and
how many files changed, and which one is **Newest** and which is **Deployed**.
**Changes** shows the lines against the version before it, or against the files
now. A viewer sees only the requests.

## Restore

**Restore** at a version shows what would change in the files and the
entrypoint. **Restore** there writes them and keeps them as a new version. Only
an owner signed in with a browser can.

- **Nothing is deployed.** Plan it on the stack's page. Until your apply
  succeeds, schedules, triggers, runs, backups and the API are refused for the
  stack (`source_restored`), as after [an agent's draft](security.md#agents).
- If anything changed since you opened the review, nothing is restored.
- A file in the folder that is not one of the stack's files is left alone. If the
  restore would have to write over it, nothing is restored.

To run an earlier deploy again without changing the files, use
[Go back to this version](going-back.md#go-back-to-this-version).

## Clear history

At the end of **History**. It deletes every version but the files as they are
now. Requests stay. [Backups of Brine](control-plane-recovery.md) made earlier
still have the old versions: a secret that was once in a file is gone only when
those are gone too, so replace it.

Deleting a stack deletes its versions.

## Where it is

In `<data-dir>/history`, as private Git repositories that Brine's backups
include. It needs Git 2.36 or later, which the container image has. Without it
Brine works as before, and **History** says that no versions are kept.

API: [`GET /api/stacks/{host}/{name}/versions`](api.md), for whoever may read the
stack's files. `how` is `browser`, `api`, `agent`, `update-rule`, `restore` or
`outside`. A token cannot restore or clear.
