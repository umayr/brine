---
title: Access and approval
description: Choose which stacks each person reaches and what they may do, and require a second person to approve deploys of a stack.
---

Choose who reaches which stack, and who may change it.

## Give access

:::danger
**Edit** is trust: an editor can read any shared variable, and a recipe reaches whatever its host can. On Brine's host, that includes Brine itself.
:::

For a person who [signs in through your provider](/access/provider/), without group flags:

1. Open **Settings → People** and press their name.
2. Check the e-mail and subject. A name is whatever the person chose.
3. Press **Add**. Choose all stacks, a group or a stack, then a level.
4. Press **Save**.

![A person with access to two groups and one stack](shot:person)

| Level | On those stacks, they may |
|---|---|
| **View** | See what runs, logs, history and update notices |
| **Deploy** | Also see files, plan, deploy, update, stop and start, and run jobs |
| **Propose** | Also suggest changes to files, which an owner accepts |
| **Edit** | Also save files, variables and typed secrets, and restore earlier files |

**Propose** and **Edit** include **Deploy**. Give **Propose** to people you do not trust with **Edit**.

:::caution
A change at the provider applies only at the next sign-in, and tokens can work 30 days more. To stop someone now, press **Disable**.
:::

## Roles

A role covers every stack: **viewer** is **View**, **deployer** is **Deploy**, and an **owner** may do everything.

## Propose a change

With **Propose**, in the browser:

1. Open the stack's **Compose** tab and change the files.
2. Press **Validate**, then **Propose**. It shows **Waiting**, and nothing is deployed.

![A proposal that waits, on the Compose tab](shot:proposal)

## Accept a proposal

1. As an owner, open it from **Needs attention** or the stack's **Overview**.
2. Read it, then press **Accept** or **Discard**, as for [an agent's draft](/automation/coding-agents/#review-a-draft).
3. After **Accept**, press **Plan** on the stack and apply it.

![An owner's review of a proposal](shot:proposal-review)

## Need a second person

1. As an owner, open the stack and press its name.
2. Beside **Approval**, press **Change**, then **Turn on**.

Now whoever plans cannot apply, owners included. Another person opens the stack and presses **Approve**.

<details>
<summary>People with only some stacks</summary>

They see their stacks and nothing of the others, not even names. Hosts, Resources, Containers, Activity and most settings are closed to them. They cannot move a stack, take over containers or pull from Git.

If two lines cover a stack, the higher level counts. A line for a group follows the group. A stack made again under the same name needs a new line.

To see who reaches a stack, open it, press its name, then the number beside **Access**.

</details>

<details>
<summary>What <strong>Propose</strong> and <strong>Edit</strong> leave closed</summary>

Neither makes, deletes, renames or moves a stack, removes data or binds secrets to a provider. An editor cannot take over containers. A stack from Git keeps its files in its repository.

An editor sees only the shared variables that the stack reads. A proposer cannot change variables, delete files or choose another entrypoint. Their tokens do what a deployer's do.

**Take back** removes a proposal. Each person has one a stack, for 14 days. If the files change first, **Propose** keeps both changes, or asks before removing lines. After **Accept**, Brine refuses the stack's schedules, triggers, routines, backups and API calls until you apply.

</details>

<details>
<summary>Roles, groups and how long access lasts</summary>

A deployer also goes back, takes down, runs backups, pulls from Git, takes over containers and makes networks. A viewer sees no files, variables or secrets. Only an owner can delete data, tear down, restore data, use emergency stop, or pull and remove images. To make an owner, press **Make owner** on their page. With [group flags](/access/provider/), the groups give the role at each sign-in instead.

Anyone your provider lets in can wait in **Settings → People**, so limit who may use Brine there. At most 50 people wait; **Remove waiting** empties the list. In several groups, the highest role wins. In none, the person does not get in. The local owner cannot be disabled, lowered or removed. In Brine and its audit log, a person is `sso:<username>`.

A session lasts up to `--session-ttl` (12 hours). A person's [tokens](/access/tokens/) work up to 30 days after their last sign-in. **Disable** stops sessions, tokens, open log streams and consoles at once. An operation already sent to a host still finishes. To let the person in again, press **Enable** on their page.

</details>

<details>
<summary>What approval covers and blocks</summary>

It checks who planned, not who wrote the change, and an owner can turn it off. Your local password and your provider account count as two people. If only the local owner can sign in, you can never apply your own plans.

It covers deploy, update, go back, recover, jobs, down, teardown, restore and accepting data. Stop, start and restart need no second person.

A token can plan but never approve. Git auto-deploy and triggers plan and wait. Anyone who has not changed the files, variables, secrets or target since the last approved deploy can approve such a plan.

While approval is on, you cannot delete the stack, give it an update rule or [move it with its data](/stacks/move/). **Turn off** asks for the owner password, or **Sign in again**. [Alerts](/automation/alerts/) can tell you that a deploy waits.

</details>
