---
title: Groups and runs
description: Gather stacks into groups, and plan, update, restart or back up several in order.
---

Act on several stacks at once, in the order you choose.

## Make a group

Under **Settings → Groups**, add a group, choose its stacks and move them up or down. A stack can be in several groups. Only an owner changes groups, and removing one removes no stack. Brine keeps 20 groups of up to 50 stacks.

![A group of stacks](shot:groups)

On **Stacks**, pick a group to see only its stacks, or press **By group**. **Plan**, **Update**, **Restart**, **Stop** and **Start** under a group open a new run in that order. Nothing is sent until you press **Run**, as below. A stop goes from the last stack to the first.

## Set up a run

A run is one action over several stacks: deploy, update, restart, stop, start or back up. Open **Runs** in the menu next to **Settings** (under **More** on a phone), press **New run**, pick the stacks and order them, then **Save run**. The run keeps this list, even if the group changes. You can give it a daily time and time zone.

![A run over several stacks with its steps](shot:runs)

## Run it

1. Press **Plan run**. It changes nothing, but an update pulls images.
2. If any stack is refused, the run cannot start. A stack with nothing newer shows **Up to date** and gets nothing.
3. Press **Run**. Only the person who planned it can start it.

Each step is an ordinary request of its stack, with the same checks and history. Stacks go one after another.

:::caution
A step that fails, is refused, needs a second person or ends unknown stops the run. Stacks already done are not rolled back.
:::

An update rolls back a failed step where the host can. It deletes no expired saved data and removes no service. Do those on the stack's page.

An update run marks a stopped stack **Skipped**. Press **Update** on the stack's page to update one. A crashed stack is not stopped, so it is updated.

## Scheduled runs

A schedule needs webhooks to be on and follows the same limits as other [schedules](/automation/webhooks/). A back-up step needs the stack's [daily backup](/backups/daily/) set up.

A run up to an hour late still starts. Later, or while the previous one still runs, it is recorded as skipped. If Brine restarts in the middle, the run is **Interrupted** and does not go on: make a new run for the rest.

Saving or changing a scheduled run needs an owner signed in with a browser. Signing out or losing the role stops a run that you started.

## Order after a reboot

The engine starts containers in its own order, which Brine cannot set. Where [Brine starts apps itself](/stacks/keep-running/), a stack waits for those before it in the first group, by name, that holds both, for at most a few minutes.

## Update rules

A group can have an [update rule](/updates/images/) for all its stacks. A stack's own rule wins. A stack in two groups with a rule has none until you choose one on its page.
