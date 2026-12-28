---
title: File history
description: See earlier versions of a stack's files, compare them and restore one.
---

Every save keeps a version of your stack's files, so you can see what changed and bring an old version back.

A version holds the files and which one is the entrypoint. It does not hold variables, secrets, volumes or what your apps write. A file changed outside Brine is kept as a version before the next save, plan or restore.

Stacks from [Git](/stacks/git/) have no versions here. Their history is in the repository.

## See what changed

Open the stack's **History** tab. It lists versions and deploys in one timeline. A version shows who saved it, how many files changed, and whether it is **newest** or **deployed**.

Open a version to see its changes. Viewers see only the deploys.

## Restore a version

1. On **History**, press **Restore** beside the version. The **Restore** button at the top of the stack's page lets you choose one too.
2. Read what changes.
3. Press **Restore**. Brine writes the files and keeps them as a new version.
4. Press **Plan** on the stack's page and apply it.

![The versions of a stack's files with the difference and Restore](shot:files-restore)

Only an owner signed in with a browser can restore. Nothing is deployed until you apply a plan.

Until you do, schedules, webhook triggers, runs, backups and the API are refused for the stack. They would otherwise deploy files nobody has checked.

A restore does nothing if something changed since you opened the review, or if it would overwrite a file in the folder that is not part of the stack.

**Restore** changes files only. To run an earlier deploy again, use [**Go back**](/stacks/going-back/). To put an app's data back, use [**Restore data**](/backups/data/#restore-data).

## Clear history

**Clear history**, at the end of the **History** tab, deletes every version but the files as they are now. The list of deploys stays.

:::caution
[Backups of Brine](/backups/brine/) made earlier still hold the old versions. If a password was ever written in a file, change the password too.
:::

Deleting a stack deletes its versions. If Brine says no versions are kept, it cannot use Git 2.36 or later. The container image includes it.
