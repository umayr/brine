---
title: Stop and delete
description: Stop an app, take its containers down, delete its data or remove the stack from Brine.
---

Turn an app off, or remove it. Each of these is planned, reviewed and then sent, like a deploy.

| You want | Press | Keeps |
|---|---|---|
| To pause the app | **Stop** | Containers and all data |
| To remove the containers | **Down** | Images, volumes, networks, files |
| To also remove images and networks | **Teardown** | Volumes and files, unless you say otherwise |
| To remove the stack from Brine | **Delete** | Every volume |

Only the owner can use **Teardown** and **Delete**.

**Start** and **Restart** run the containers that are stopped or running. They also write the stack's secrets, but they are not deploys. A single container has its own **Start**, **Stop** and **Restart**. On the **Containers** page, **Emergency stop** stops one directly in the engine.

**Down** runs the stack's down jobs. **Teardown** skips them, asks you to type the stack's name, and keeps anything that something else uses. If the stack file cannot be read, Stop, Down and Teardown find containers by their labels, and the review says so.

## Delete a stack's data

In the **Teardown** review, tick **Also delete this stack's data**. The review lists every volume that will be deleted and every one that is kept, with the reason.

:::danger
Deleted volumes cannot be brought back. Saved copies kept in a service's own data volume are deleted with it.
:::

A volume is deleted only if your recipe names it, Brine made it for this stack and no container uses it. A stopped stack that shares a volume is not detected.

Always kept: external volumes, folders you mount, volumes without labels, other drivers or driver options, saved-copy storage and, while there are saved copies, volumes no service uses.

Triggers, schedules, Git auto-deploy and the API cannot ask for this.

## Delete the stack

**Delete** asks you to type the name. It never deletes a volume. The stack's [file history](/stacks/file-versions/), variables, schedules and triggers go with it. A stack that needs a second person cannot be deleted.

- **On Brine's own host**, Delete first takes the app down, and deletes only if that succeeds. The stack's own data folder stays, and a new stack of that name finds it.
- **On a paired host**, Delete removes only Brine's record, and only when the host is connected, shows none of its containers and has no open request. Run **Teardown** first. For a host that is gone, see [hosts](/hosts/add/).

Tick **Also delete the secret files Brine wrote there** to remove them. Other files stay. The deploy records stay in Brine, but a new stack of the name starts without them.

## If a down or teardown fails

Do not retry at once. Check the stack's **Overview** and the host, and clean up by hand if needed. Do not prune the engine. An unknown result means data may be partly gone: inspect the volumes.
