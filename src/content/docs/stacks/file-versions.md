---
title: Restore earlier files
description: Compare earlier versions of a stack's files and restore one.
---

Every save, and every [push with Git](/stacks/git-access/), keeps a version of the files that you can bring back.

## Restore a version

1. Open the stack's **History** tab.
2. Open a version to see its changes.
3. Press **Restore** beside the version.
4. Read what changes and press **Restore**.
5. Press **Plan** on the stack's page and apply it.

![One version of a stack's files with its difference and Restore](shot:files-restore)

Only an owner, or a person with [**Edit**](/access/people/#give-access), can restore, signed in with a browser. Until you apply, Brine refuses the stack's schedules, webhook triggers, routines, backups and API calls.

## What a version holds

A version holds the files and which one is the entrypoint. It does not hold variables, secrets, volumes or what your apps write.

To run an earlier deploy, use [**Go back**](/stacks/going-back/). To put an app's data back, use [**Restore data**](/backups/data/#restore-data). Stacks from [Git](/stacks/git/) have their history in the repository.

## Clear history

**Clear history**, at the end of the **History** tab, deletes every version except the current files. The list of deploys stays. Deleting a stack deletes its versions too.

:::caution
Earlier [backups of Brine](/backups/brine/) still hold the old versions. If a password was ever written in a file, change the password.
:::

<details>
<summary>A restore does nothing, or no versions are kept</summary>

A restore does nothing if something changed since you opened the review. The same applies if it would overwrite a file that is not part of the stack.

If Brine says no versions are kept, it cannot use Git 2.36 or later. The container image includes it.

</details>

<details>
<summary>You changed a file outside Brine</summary>

Brine keeps it as a version before the next save, plan or restore.

</details>
