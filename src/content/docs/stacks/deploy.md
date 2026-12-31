---
title: Plan and deploy
description: See what a deploy changes, apply it and handle the result.
---

See what would change on the host, then apply it.

## Apply a plan

1. Press **Plan** on a stack.
2. Read the changes and the warnings.
3. Press **Apply to** your host, or **Discard**.

![A plan that changes two lines of prometheus.yml and restarts one container](shot:plan)

For a changed file, such as `prometheus.yml`, the plan shows its lines since the last deploy, with a count such as `+2 −2`. It also names the containers that restart for it. A file such as `.env` shows the count only.

A failed check turns **Apply** off. A check that could not be made only warns. For a missing shared network, press **Create network**.

## Choose options

:::caution
Deleted snapshots cannot be brought back.
:::

| Option | Effect |
|---|---|
| **Roll back if it fails, except data** | On by default. Puts the old containers back |
| **Also remove** a service, not volumes | Removes the container of a removed or renamed service. Turns rollback off |
| **Take over** | Replaces [containers Brine did not make](/start/bring-in/#take-over) |
| **Use the existing data in these volumes** | Needed if the host has volumes for this stack. To start empty, rename the volume |
| **Update** a service **without saving it** | Skips the [save of its data](/backups/data/) |
| **Delete expired snapshots after this succeeds** | Deletes old saved data |

## Read the result

Open the result on **Overview** to see why. Check [what it leaves behind](/start/how-a-deploy-works/#read-the-result).

**Cancel** asks a deploy to stop. A service already stopped is still replaced or started.

Brine never retries a request. Fix the cause and plan again. Before **Plan a retry** of a job, check what it changed, because it may have run.

## Unknown outcome

**Deploy outcome unknown** blocks the stack.

1. Press **Ask again**, in case the host can answer now.
2. Check the containers and the engine on the host.
3. Open the line and press **Unblock**.

If the page says **An update was interrupted**, **Unblock**, then [recover](/stacks/going-back/#recover-a-cut-off-update).

## Match the host to your files

| You see | Do |
|---|---|
| **Changed outside Brine** | **Plan** to put it back |
| **Pulled image not deployed** | **Plan** to use the pulled image |
| **Changes not deployed** | **Plan** to send your newer files or variables |
| **Not compared with the last deploy** | Check the host's connection |

<details>
<summary>A second person must approve</summary>

With **Approval** on for a stack, the person who made a plan cannot apply it. Someone else presses **Approve**. See [People](/access/people/).

![A deploy that waits for a second person](shot:approval)

</details>

<details>
<summary>The host has no record of an unknown request</summary>

**Mark not received** makes the host refuse that request from then on. The outcome stays unknown in **History**.

</details>
