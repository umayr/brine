---
title: Move a stack
description: Move a stack with its volumes and folders from one host to another.
---

Move an app and its data to another host.

You must be the owner, and both hosts need [deploy access](/hosts/add/).

:::caution
The old host keeps the data. Once both copies exist, starting the old one again gives you two apps with different data.
:::

## Move it

1. Press the stack's name, **Change** beside **Target**, then **Move with its data**.
2. Choose the host and press **Review**. Read what is copied and how long the app is down.
3. Type the stack's name and press **Move**. The app goes down, its data is copied and the target changes.
4. Press **Plan** and apply. This starts the app on the new host.
5. Check the app, then point your DNS or proxy there.
6. Save triggers, schedules, update rule and backup again. Turn Git auto-deploy on again.

![The review of moving a stack to another host](shot:move)

Brine never deletes the old data. The page lists what to delete once you trust the new host.

## Move back

:::danger
The old host has the data as it was at the move. Everything written on the new host since then is missing there.
:::

Press **Move back**, then **Plan** and apply.

## What Brine refuses

- Hosts with a different engine (Docker and Podman) or CPU type.
- A stack that needs a second person, has an unfinished request, or that Brine did not deploy.
- A stack that runs Brine or an agent.
- Anonymous volumes, volumes with a driver or options, and volumes another app uses.
- Device files and mounts inside data.
- A new host that has the stack or its volumes already, or too little space.
- A mount of the stack's own folder by its full path. Write it as `./data`, deploy and review again.

For what it refuses, you can [move by hand](/stacks/move-by-hand/).

If a review shows **End the unfinished move**, go on only if the stack runs nowhere else.

<details>
<summary>If the move stops, you want to cancel, or you reuse the name</summary>

If Brine cannot tell what happened, the move waits for you. Press **Continue**.

While it moves, you can edit the stack's files but nothing else. You can close the page.

Until you delete the old data, a new stack of the same name cannot start on the old host. Containers kept from a **Take over** stay there too, stopped. Find them under **Containers**.

**Cancel move** works until the target changes. It deletes the copies and leaves the app down. Press **Plan** to start it on the old host.

</details>
