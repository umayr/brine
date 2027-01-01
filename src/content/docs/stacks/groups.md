---
title: Group stacks
description: Gather stacks into groups, and make a routine of a group in one press.
---

Keep stacks that go together in a group, in the order they belong.

## Make a group

1. Open **Settings → Groups**. Only an owner can change groups.
2. Add a group and choose its stacks.
3. Move them into order.

![Settings, Groups with two groups](shot:groups)

## Make a routine from a group

On **Stacks**, choose a group (press **By group** to see them together), or open **Settings → Groups**. Press **Plan**, **Update**, **Restart**, **Stop** or **Start** beside the group. Brine opens **New routine** with its stacks and action chosen. Type a **Name**, press **Save**, then [plan and run it](/automation/routines/).

Removing a group removes no stack.

<details>
<summary>Start stacks in order after a reboot</summary>

The engine starts containers in its own order, which Brine cannot set. Where [Brine starts apps itself](/stacks/keep-running/), a stack waits for those before it, for at most a few minutes. A [foundation](/stacks/keep-running/#start-first-update-last) comes before every other stack. Elsewhere the first group by name that holds both says which is first.

</details>

<details>
<summary>Update a group by a rule</summary>

A group can have an [update rule](/updates/images/) for all its stacks. A stack's own rule wins. A stack in two groups with a rule has none until you choose one on its page.

</details>
