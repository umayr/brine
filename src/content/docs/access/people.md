---
title: Roles and approval
description: Choose what each person may do, and require a second person to approve deploys of a stack.
---

Choose what each person may do, and require approval for deploys.

## Roles

People who [sign in through your provider](/access/provider/) get one of these:

| Role | May |
|---|---|
| **viewer** | See what runs, logs, deploy history, runs and update notices. No files, variables or secrets |
| **deployer** | Also see files, plan, deploy, update, go back, start, stop, restart, take down, run jobs and backups, pull from Git and make networks |
| **owner** | Everything, including changing files, people, hosts, settings and alerts |

Only an owner can delete data, tear down, restore, take over, use emergency stop, or pull and remove images. A deployer runs what an owner wrote and cannot change it.

## Give roles

With [group flags](/access/provider/), the groups decide at each sign-in. Without them:

1. Open **Settings → People**.
2. Check the e-mail and subject. A name is whatever the person chose.
3. Choose a role and press **Save**. For **owner**, also confirm with your password or **Sign in again**.

![Settings, People and access](shot:people)

Anyone your provider lets in can wait here, so limit who may use Brine there.

:::caution
A change at the provider applies only at the next sign-in, and tokens can work 30 days more. To stop someone now, press **Disable**.
:::

## Need a second person

1. As an owner, open the stack and press its name.
2. Beside **Approval**, press **Change**, then **Turn on**.

Now whoever plans cannot apply, owners included. Another person opens the stack and presses **Approve**.

![A deploy that waits for a second person](shot:approval)

It checks who planned, not who wrote the change, and an owner can turn it off. Your local password and your provider account count as two people. If only the local owner can sign in, you can never apply your own plans.

<details>
<summary>More than one group, long waiting lists and names</summary>

In several groups, the highest role wins. In none, the person does not get in. The local owner cannot be disabled, lowered or removed.

At most 50 people wait. Beyond that, a new one replaces the one who has waited longest. **Remove waiting** empties the list. In Brine and its audit log, a person is `sso:<username>`.

</details>

<details>
<summary>How long access lasts after a change</summary>

A session lasts up to `--session-ttl` (12 hours). A person's [tokens](/access/tokens/) work up to 30 days after their last sign-in. **Disable** stops sessions, tokens, open log streams and consoles at once. An operation already sent to a host still finishes.

</details>

<details>
<summary>What approval covers and blocks</summary>

It covers deploy, update, go back, recover, jobs, down, teardown, restore and accepting data. Stop, start and restart need no second person.

A token can plan but never approve. Git auto-deploy and triggers plan and wait. Anyone who has not changed the files, variables, secrets or target since the last approved deploy can approve such a plan.

While approval is on, you cannot delete the stack, give it an update rule or [move it with its data](/stacks/move/). **Turn off** asks for the owner password, or **Sign in again**. [Alerts](/automation/alerts/) can tell you that a deploy waits.

</details>
