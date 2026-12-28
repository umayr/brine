---
title: Move to another host
description: Move a stack with its volumes and folders from one host to another.
---

Move an app and its data to another host. The app is down while it moves. You need to be the owner.

:::caution
The old host keeps the data. Once both copies exist, starting the old one again gives you two apps with different data.
:::

## Move with Brine

Both hosts need [deploy access](/hosts/add/).

1. Press the stack's name, **Change** beside **Target**, then **Move with its data**.
2. Choose the host and press **Review**. Brine lists what it will copy with sizes, how long the app is down and anything that blocks the move. Nothing changes.
3. Type the stack's name and press **Move**. Brine takes the app down, copies and compares each volume and folder, then changes the target.
4. Press **Plan** and apply on the new host. The app does not start by itself. Check it.
5. Point your DNS or proxy at the new host. Save again the triggers, schedules, update rule and backup, and turn Git auto-deploy back on.

![The review of moving a stack to another host](shot:move)

While it moves you can edit the stack's files, but nothing else. You can close the page.

- If Brine cannot tell what happened, the move waits for you. Press **Continue**.
- **Cancel move** works until the target changes. It deletes the copies and leaves the app down, so press **Plan** to start it on the old host.

## Move back to the old host

**Move back** takes the app down on the new host and returns the stack to the old one. Then **Plan** and apply.

:::danger
The old host has the data as it was at the move. Everything written on the new host since then is missing there.
:::

Brine never deletes the old data. The page lists what to delete by hand once you trust the new host. Until then, a new stack of the same name cannot start on the old host.

## What Brine refuses

- Hosts with a different engine (Docker and Podman) or CPU type.
- A stack that needs a second person, has an unfinished request, or that Brine did not deploy.
- A stack that runs Brine or an agent.
- Anonymous volumes, volumes with a driver or options, volumes that another app uses, device files and mounts inside data.
- A new host that already has the stack or its volumes, or has too little space.
- A mount of the stack's own folder by its full path. Write it as `./data`, deploy and review again.

For what it refuses, you can [move by hand](/stacks/move-by-hand/).

A review that shows **End the unfinished move** means a host still remembers a move that Brine no longer knows, such as after a restore of Brine. Go on only if the stack does not run anywhere else.
