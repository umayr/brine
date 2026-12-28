---
title: Plan and deploy
description: See what a deploy changes before it runs, choose its options and handle the result.
---

Press **Plan** on a stack to see each container it would create, replace or remove. Nothing changes until you apply the plan.

## Read the plan

![A plan that changes an image, with the difference open](shot:plan)

Read the changes and the warnings, then press **Apply to** your host. **Discard** throws the plan away.

A failed check turns **Apply** off and says what to fix. A check that could not be made only warns.

![A plan refused because of a clear problem](shot:plan-problem)

If a shared network is missing, press **Create network**. Brine creates it and plans again.

## Options in a plan

A plan shows only the options that apply.

| Option | Effect |
|---|---|
| **Roll back if it fails, except data** | On by default. Puts the old containers back |
| **Also remove** a service, not volumes | Removes a container whose service left the file. Turns rollback off |
| **Take over** | Replaces [containers Brine did not make](/start/bring-in/#take-over) |
| **Use the existing data in these volumes** | Needed when the host already has volumes for this stack |
| **Update** a service **without saving it** | Skips the [save of its data](/backups/data/) |
| **Delete expired snapshots after this succeeds** | Deletes old saved data |

:::caution
Deleted snapshots cannot be brought back.
:::

If you use the existing data, the app starts with what is in the volumes. To start empty, give the volume another name in your stack file.

A service that you removed or renamed keeps its container, unless you tick **Also remove**.

## Results

The plan gives way to progress, then to the result on **Overview**. Open the line for the reason, the steps and each container's output. [The outcomes](/start/how-a-deploy-works/#read-the-result) say what each result leaves behind.

![A failed deploy that went back to the old containers](shot:deploy-rolled-back)

You can close the page. The deploy goes on. **Cancel** asks it to stop, but a service that is already stopped is still replaced or started.

## Try again

Brine never retries a request. Fix the cause and press **Plan** again.

If a job ended with no known result, Brine offers **Plan a retry**. Check what the job changed first, because it may have run.

## Unknown outcome

**Deploy outcome unknown** blocks the stack.

1. Press **Ask again**, in case the host can answer now.
2. Check the containers and the engine on the host.
3. Open the line and press **Unblock**.

The outcome stays unknown in **History**. If the host has no record of the request, **Mark not received** makes it refuse that request from then on.

If an update or take-over was cut off, the page says **An update was interrupted**. **Unblock** first, then [recover](/stacks/going-back/#recover-finishes-a-cut-off-update).

## Drift

The stack page compares the host with the last deploy that succeeded.

| Line | What to do |
|---|---|
| **Changed outside Brine** | Open it to see what differs, then **Plan** to put it back |
| **Pulled image not deployed** | **Plan** to use the image that was pulled |
| **Changes not deployed** | **Plan** to send your newer files or variables |
| **Not compared with the last deploy** | Check that the host is reachable |

## Second person

If **Approval** is on for a stack, the person who made a plan cannot apply it. Someone else presses **Approve**. See [People](/access/people/).
