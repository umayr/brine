---
title: Run stacks together
description: Gather stacks into groups, and plan, update, restart or back up several in order.
---

Act on several stacks at once, in the order you choose.

:::caution
A run stops at a step that fails, is refused, needs a second person or ends unknown. Stacks already done are not rolled back.
:::

## Make a group

1. Open **Settings → Groups**. Only an owner can change groups.
2. Add a group and choose its stacks.
3. Move them into order.

![A group of stacks](shot:groups)

## Act on a group

1. On **Stacks**, press **By group**.
2. Under the group, press **Plan**, **Update**, **Restart**, **Stop** or **Start**. A new run opens.
3. Press **Save run**, then **Plan run**, then **Run**. Nothing is sent before **Run**.

Stacks go one after another. A stop goes from the last stack to the first. Removing a group removes no stack.

## Save a run

1. Open **Runs** in the menu, next to **Settings** (under **More** on a phone).
2. Press **New run**.
3. Choose deploy, update, restart, stop, start or back up.
4. Pick the stacks, order them and press **Save run**.
5. Press **Plan run**. It changes nothing, but an update pulls images.
6. Press **Run**. Only the person who planned it can start it.

![A run over several stacks with its steps](shot:runs)

If one stack is refused, the run cannot start.

## Run it every day

Give the run a daily time and time zone. A back-up step needs the stack's [daily backup](/backups/daily/) set up. Webhooks must be on, as for other [schedules](/automation/webhooks/).

<details>
<summary>If a run skips a stack or does not finish</summary>

- A stack with nothing newer shows **Up to date** and gets nothing.
- An update run marks a stopped stack **Skipped**. Press **Update** on the stack's page. A crashed stack is updated.
- An update rolls back a failed step where the host can.
- An update run deletes no expired saved data and removes no service. Do those on the stack's page.
- A scheduled run up to an hour late still starts. Later, or while the previous one runs, it is skipped.
- If Brine restarts in the middle, the run is **Interrupted**. Make a new run for the rest.
- Saving or changing a scheduled run needs an owner signed in with a browser.
- Signing out or losing the role stops a run that you started.

A saved run keeps its list of stacks, even if the group changes.

</details>

<details>
<summary>Start stacks in order after a reboot</summary>

The engine starts containers in its own order, which Brine cannot set. Where [Brine starts apps itself](/stacks/keep-running/), a stack waits for those before it, for at most a few minutes. It uses the first group, by name, that holds both.

</details>

<details>
<summary>Update a group by a rule</summary>

A group can have an [update rule](/updates/images/) for all its stacks. A stack's own rule wins. A stack in two groups with a rule has none until you choose one on its page.

</details>
