---
title: Go back and recover
description: Undo a failed deploy, finish an update that was cut off, or run an earlier deploy again.
---

Here you get an app back to containers that worked. Pick what you want to do:

| You want | Use |
|---|---|
| A failing deploy to undo itself | [Rollback](#rollback) |
| To settle an update that was cut off | [Recover](#recover) |
| To run an earlier successful deploy again | [Go back](#go-back) |
| Your files as they were, without deploying | [File history](/stacks/file-versions/) |
| A service's saved data back | [Restore data](/backups/data/) |

:::caution
Rollback, Recover and Go back change containers, never your data. What a newer version wrote to a volume or database stays, and an older version may not read it.
:::

## Rollback

**Roll back if it fails, except data** is ticked by default on a deploy or update plan. Brine keeps the old containers until every service you deploy is ready. If one fails, takes too long or you cancel, it puts them back.

![A deploy that failed and went back to the old containers](shot:deploy-rolled-back)

The result reads **Deploy failed, rolled back**. A file that a service binds goes back with its container.

- "Ready" means the health check in your recipe. A health check that only the image declares is not waited for.
- Some stacks cannot be rolled back, such as those with jobs that run on deploy, or with a shared network. Brine says why and offers a plan without it. If that deploy fails, new containers stay as they are.
- If Brine cannot tell whether all containers are back, the outcome is unknown and the stack is blocked. Check the host, then press **Unblock**.

Automatic deploys (Git, webhooks, schedules) have their own switch. Press the stack's name, then **Change** beside **Updates**, and set **Roll back a failed automatic deploy**. It is on for new stacks, and only an owner can change it.

With it on, a stack that cannot be rolled back is not deployed at all. If the old copy of a bound file cannot be kept (it is missing, or they total over 64 MiB), the update runs without rollback and says so.

## Recover

If an update or a take-over is killed halfway, the old containers stay set aside and Brine refuses to deploy the stack. Press **Unblock** first if a request is unknown. Then, on the stack's page, choose:

- **Recover previous containers** puts the old containers and bound files back.
- **Recover current containers** keeps the new ones.

Read the list of containers and files, then apply. This works even when your stack files are broken. Brine never removes set-aside containers or their images by itself.

## Go back

On **History**, **Go back to …** deploys an earlier successful deploy again, with the same files and image versions. The button names what it goes back to. Nothing is pulled, and you review the plan like any deploy.

![The review of going back to an earlier deploy](shot:going-back)

- Variables and secrets are the current ones. The review names variables that changed.
- Jobs that run on deploy run again.
- Your files do not change. **Restore** on the stack's page brings them back too (not for Git stacks).
- If Git auto-deploy is on, the review offers to pause it. Otherwise the next commit deploys the newer version again.
- If you saved data around that time, the review offers to restore it, unticked.
- While an old version runs, Brine does not check it for newer images.

If there is no button, **History** says what is missing: the image, the files, or an agent that can do it. Brine keeps two replaced images for each service on the host so that you can go back. Do not prune a host that Brine deploys to.
