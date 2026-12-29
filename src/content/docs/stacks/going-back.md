---
title: Go back and recover
description: Run an earlier deploy again, roll back a failing one or finish a cut-off update.
---

Get an app back to containers that worked.

:::caution
These bring back containers, never data. What a newer version wrote stays, and an older version may not read it.
:::

| You want | Do |
|---|---|
| Undo a deploy that is failing | Keep rollback on |
| Run an earlier deploy | **Go back** |
| Bring back [earlier files](/stacks/file-versions/), without deploying | **Restore** |
| Bring back [saved data](/backups/data/), then deploy | **Restore data** |
| Finish a cut-off update | **Recover** |

## Go back to an earlier deploy

1. Open **History** and press **Go back to …** beside a deploy that succeeded.
2. Read the plan and apply it.

![The review of going back to an earlier deploy](shot:going-back)

It uses that deploy's files and images, and pulls nothing. Variables and secrets are today's. Jobs that run on deploy run again. If Brine saved data then, you can tick to restore it.

Your files stay as they are, so the next **Plan** offers the newer version again. With Git auto-deploy on, leave the offer to pause it ticked. Otherwise a new commit replaces your choice.

Do not prune images on a host that Brine deploys to. **Go back** needs them.

## Keep rollback on

Leave **Roll back if it fails, except data** ticked in a plan. If a service fails, takes too long or you cancel, the old containers come back.

Give each service a health check in your stack file; one only in the image is not waited for. To test the app itself, add a [`check` job](/stacks/jobs/#check-an-update).

## Recover a cut-off update

A stopped update or take-over leaves the old containers aside. The page says **An update was interrupted**, and nothing deploys.

1. If the request is unknown, press **Unblock**.
2. Press **Recover previous containers** for the old ones, or **Recover current containers** for the new ones.
3. Read the list of containers and files, then apply.

This works even when your stack files are broken.

<details>
<summary>There is no <strong>Go back</strong> button</summary>

**History** says what is missing. Brine keeps two replaced images for each service.

</details>

<details>
<summary>A plan offers no rollback</summary>

Some stacks cannot be rolled back, such as those with `beforeUp` or `afterUp` jobs, or a shared network. Brine says why and offers a plan without rollback.

If Brine cannot tell whether the old containers are back, the [outcome is unknown](/stacks/deploy/#unknown-outcome).

</details>

<details>
<summary>An automatic deploy is refused or does not roll back</summary>

Git auto-deploy, webhooks, schedules and update rules have their own setting. Press the stack's name, then **Change** beside **Updates**. Find **Roll back a failed automatic deploy**. It is on for new stacks, and only the owner can change it.

While it is on, a stack that cannot be rolled back is not deployed at all. But if Brine cannot keep the old copy of a mounted file, it deploys without rollback and says so.

</details>
