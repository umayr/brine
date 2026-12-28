---
title: When a deploy fails
description: What a failed, interrupted or unknown dill command leaves behind, and what to do next.
---

Here you find what is left on your host after something went wrong, and how to get it
running again. In Brine, start at [how a deploy works](/start/how-a-deploy-works/).

## Before anything stops

`dill up` first pulls images and creates a test container for each service it will
change. It also checks [storage markers](/recipes/data/#storage-markers). If that fails,
your containers, volumes and networks are as before.

A test cannot find a busy port, a command that does not start, or a service that never
gets ready. Then the old container may be gone and the service is down.

## After a failed `up`

New containers stay, so you can read their logs. Services that `up` did not reach keep
their old containers. Old containers and migrated data are not put back.

1. Read the logs of the service the error names: `dill logs web`.
2. Fix the recipe.
3. Run `dill up` again. If nothing changed in the recipe and the service still never gets
   ready, add `--force-recreate`.

Jobs after the start that were skipped are not run later; run them with `dill job`.
Ctrl-C leaves the same state, and can take a few minutes to end.

`up` and `wait` fail at once when a container is unhealthy, restarts after a crash, or has
ended for good.

## After `up --rollback`

With `--rollback`, old containers are kept as `NAME.dill-previous` and put back if the
new ones fail. It does not work with `--prune`, with jobs around start and stop, or when a
replaced service shares a network.

:::caution
Rollback does not restore data. A database that was migrated stays migrated, so back up
first.
:::

| You see | Do |
|---|---|
| `rollback incomplete` | Check `dill ps`, then `dill recover --previous` |
| The update is live, but an old container was not removed | `dill recover --current` |
| Dill was killed, and `plan` refuses the stack | `dill recover --previous` for the old, `--current` to keep the new |

`dill recover` alone only lists. Until you recover, a restart of the engine can start an
old container with `restart = "always"`. Run it as the same user that ran `up`. For a
deploy that Brine sent and that replaced files, recover in Brine.

A take-over works the same way, with `NAME.dill-taken-over`.

## Unknown outcomes

When Dill loses the engine or is killed, it cannot know what happened. It retries nothing.
Look before you act.

| Interrupted | Check |
|---|---|
| `up` | `docker ps -a`; a container may exist although no ID came back |
| `down`, `stop`, `rm` | `dill ps`. Running it again is safe |
| `teardown --delete-volumes` | Each volume: data may be partly gone |
| `cp`, `exec` | A copy may be partial, and the program may still run |

If Brine deployed the stack and shows **Unknown**, inspect, then press **Unblock** there.

## Jobs

| Last run | What to do |
|---|---|
| Failed | Fix it and run again |
| Still running | Wait, or `docker stop` its `dill-job-…` container |
| Unknown, or never started | Check what it changed, then `dill job NAME --retry` |

## Rootless Podman on Ubuntu

Removing a container can report `rootless netns: kill network process: permission denied`
after it is gone. AppArmor causes it. Install a Podman package with a fixed profile; do
not turn AppArmor off.
