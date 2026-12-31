---
title: Stop and delete
description: Stop an app, take its containers down, delete its data or remove the stack from Brine.
---

Turn an app off, or remove it for good.

| You want | Press | Keeps |
|---|---|---|
| To pause the app | **Stop** | Containers and all data |
| To remove the containers | **Down** | Images, volumes, networks, files |
| To also remove images and networks | **Teardown** | Volumes and files, unless you say otherwise |
| To remove the stack from Brine | **Delete** | Every volume |

Read the plan and apply it, as for a deploy. Only the owner can use **Teardown** and **Delete**. **Start** and **Restart** bring containers back, but do not deploy.

## Delete a stack's data

:::danger
Deleted volumes cannot be brought back, nor can saved copies kept in them. Brine does not notice a stopped stack that shares a volume.
:::

1. Press **Teardown**.
2. Tick **Also delete this stack's data**.
3. Read which volumes are deleted and which are kept, and why.
4. Type the stack's name and apply.

A volume is deleted only if your recipe names it, Brine made it for this stack and no container uses it.

## Delete the stack

Press **Delete** and type the stack's name. No volume is deleted. The stack's [file history](/stacks/file-versions/), variables, schedules and triggers go with it.

| Where it runs | What happens |
|---|---|
| Brine's own host | The app is taken down first. Its data folder stays, and a new stack of that name finds it |
| A paired host | Only Brine's record goes. Run **Teardown** first |

Tick **Also delete the secret files Brine wrote there** to remove them. Other files stay. The stack's links to a secret store go with it.

## If a down or teardown fails

Do not retry at once, and do not prune the engine. Check the stack's **Overview** and the host, and clean up by hand. After an unknown result, inspect the volumes: data may be partly gone.

<details>
<summary>If Delete is refused, or the host is gone</summary>

- A stack that needs a second person cannot be deleted.
- On Brine's own host, the stack is deleted only if taking it down succeeds.
- On a paired host, it must be connected, show none of the stack's containers and have no open request.
- For a host that is gone, [free the stack from it](/hosts/settings/#free-a-stack-from-a-dead-host).
- The deploy records stay in Brine, but a new stack of the name starts without them.

</details>

<details>
<summary>What Teardown always keeps, and what it skips</summary>

Teardown keeps anything that something else uses. It always keeps:

- External volumes and folders you mount.
- Volumes without labels, or with another driver or driver options.
- Saved-copy storage and, while there are saved copies, volumes no service uses.

**Down** runs the stack's down jobs, and **Teardown** skips them. If the stack file cannot be read, containers are found by their labels, and the review says so. Triggers, schedules, Git auto-deploy and the API cannot ask to delete a stack's data.

</details>
