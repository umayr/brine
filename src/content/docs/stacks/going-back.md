---
title: Go back and recover
description: Undo a failed deploy, run an earlier deploy again or finish an update that was cut off.
---

Get an app back to containers that worked, after a bad deploy or an update that was cut off.

Three names look alike and do different things:

| Button | What it brings back | Deploys |
|---|---|---|
| **Go back** | An earlier deploy | Yes, after you review it |
| **Restore** | Earlier [versions of your files](/stacks/file-versions/) | No |
| **Restore data** | A service's [saved data](/backups/data/) | Yes, after you review it |

:::caution
Rollback, Recover and **Go back** change containers, never data. What a newer version wrote to a volume or database stays, and an older version may not read it.
:::

## Rollback undoes a failing deploy

**Roll back if it fails, except data** is ticked in a plan. If a service fails, takes too long or you cancel, Brine puts the old containers back. The result reads **Deploy failed, rolled back**.

![A deploy that failed and went back to the old containers](shot:deploy-rolled-back)

- Give each service a health check in your stack file. A health check that only the image has is not waited for.
- Some stacks cannot be rolled back, such as those with jobs that run on deploy or with a shared network. Brine says why and offers a plan without rollback.
- If Brine cannot tell whether the old containers are back, the result is unknown. Check the host, then press **Unblock**.

### Automatic deploys

Git auto-deploy, webhooks, schedules and update rules follow their own setting. Press the stack's name, **Change** beside **Updates**, and find **Roll back a failed automatic deploy**. It is on for new stacks, and only the owner can change it.

While it is on, a stack that cannot be rolled back is not deployed at all. One case differs: if Brine cannot keep the old copy of a mounted file, it deploys without rollback and says so.

## Go back runs an earlier deploy

1. Open the **History** tab and press **Go back to …** beside a deploy that succeeded.
2. Read the plan and apply it.

It uses that deploy's files and images, and pulls nothing.

![The review of going back to an earlier deploy](shot:going-back)

- Your files stay as they are, so the next **Plan** offers the newer version again. To put the old files back too, press **Restore** on the stack's page. Git stacks have no **Restore**.
- Variables and secrets are today's. The review names variables that changed.
- Jobs that run on deploy run again.
- With Git auto-deploy on, leave the offer to pause it ticked, or a new commit replaces what you went back to.
- If Brine saved data at that time, the review offers to restore it. It is not ticked.

If there is no button, **History** says what is missing. Brine keeps two replaced images for each service, so do not prune images on a host that Brine deploys to.

## Recover finishes a cut-off update

An update or take-over that stops halfway leaves the old containers aside. The stack's page says **An update was interrupted**, and Brine does not deploy the stack.

1. If the request is unknown, press **Unblock**.
2. Press **Recover previous containers** to put the old ones back, or **Recover current containers** to keep the new ones.
3. Read the list of containers and files, then apply.

This works even when your stack files are broken.
