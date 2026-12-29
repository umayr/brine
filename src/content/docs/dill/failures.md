---
title: Recover a failed deploy
description: What a failed, interrupted or unknown dill command leaves behind, and what to do next.
---

Get your app running again after a failed deploy.

In Brine, start at [how a deploy works](/start/how-a-deploy-works/).

## Before anything stops

`dill up` first pulls, checks [storage markers](/recipes/data/#require-a-storage-marker) and tests containers. If that fails, nothing changed.

A later failure, such as a busy port, can leave the service down.

## Try again after a failed `up`

New containers stay. Services that `up` did not reach keep their old containers. Old containers and migrated data are not put back.

1. Read the logs of the service the error names: `dill logs web`.
2. Fix the recipe.
3. Run `dill up` again.

## Recover after `--rollback`

:::caution
Rollback does not restore data. A database that was migrated stays migrated, so back up first.
:::

| You see | Do |
|---|---|
| `rollback incomplete` | Check `dill ps`, then `dill recover --previous` |
| `the update is live, but the previous container ... was not removed` | `dill recover --current` |
| Dill was killed, and `plan` refuses the stack | `dill recover --previous` for the old, `--current` to keep the new |

Recover soon: a restart of the engine can start an old container with `restart = "always"`.

## Check an unknown outcome

Dill retries nothing. Look first.

| Interrupted | Check |
|---|---|
| `up` | `docker ps -a`; a container may exist although no ID came back |
| `down`, `stop`, `rm` | `dill ps`. Running it again is safe |
| `teardown --delete-volumes` | Each volume: data may be partly gone |
| `cp`, `exec` | A copy may be partial, and the program may still run |

## Rerun a job

| Last run | Do |
|---|---|
| Failed | Fix it and run `dill job NAME` |
| Still running | Wait, or `docker stop` its `dill-job-…` container |
| Unknown, or never started | Check what it changed, then `dill job NAME --retry` |

<details>
<summary>When the service still never gets ready, or jobs were skipped</summary>

If you changed nothing in the recipe, add `--force-recreate` to `dill up`. Jobs that were skipped are not run later; run them with `dill job`. Ctrl-C leaves the same state as a failure.

</details>

<details>
<summary>More about <code>--rollback</code> and <code>recover</code></summary>

`--rollback` keeps old containers as `NAME.dill-previous`. It does not work with `--prune`, with `beforeUp` or `afterUp` jobs, or when a replaced service shares a network.

Run `dill recover` as the user that ran `up`. For a deploy that Brine sent and that replaced files, recover in Brine. A take-over works the same way, with `NAME.dill-taken-over`.

</details>

<details>
<summary>Rootless Podman on Ubuntu says permission denied</summary>

Removing a container can report `rootless netns: kill network process: permission denied` after it is gone. AppArmor causes it. Install a Podman package with a fixed profile; do not turn AppArmor off.

</details>
