---
title: Roles and approval
description: Choose what each person may do, and require a second person to approve deploys of a stack.
---

People who [sign in through your provider](/access/provider/) get one of three
roles. A role says what they may do. A stack can also need two people for a
change.

## Roles

| Role | May |
|---|---|
| **viewer** | See what runs, logs, deploy history, runs and update notices. No files, variables or secrets |
| **deployer** | Also see files, plan, deploy, update, go back, start, stop, restart, take down, run jobs and backups, pull from Git and make networks |
| **owner** | Everything, including changing files, people, hosts, settings and alerts |

Only an owner can delete data, tear down, restore, take over, use emergency stop,
or pull and remove images. A deployer runs what an owner wrote and cannot change
it.

The local owner cannot be disabled, lowered or removed.

## Give roles

**With group flags**, the groups decide at each sign-in. In several groups, the
highest role wins. In none, the person does not get in.

A change at the provider applies at the next sign-in. A session lasts up to
`--session-ttl` (12 hours). A person's [tokens](/access/tokens/) work up to 30
days after their last sign-in.

**Without group flags**, a new person waits with no access:

1. Open **Settings → People**.
2. Check the e-mail and subject. A name is whatever the person chose.
3. Choose a role and press **Save**. For **owner**, also confirm with your
   password or **Sign in again**.

![Settings, People and access](shot:people)

At most 50 people wait. Beyond that, a new one replaces the one who has waited longest.
**Remove waiting** empties the list. Anyone your provider lets in can join it, so
limit who may use Brine at the provider.

**Disable** stops a person's sessions, tokens, open log streams and consoles at
once. An operation already sent to a host still finishes.

In Brine and its audit log, a person is `sso:<username>`.

## Need a second person

An owner turns this on for one stack:

1. Open the stack and press its name.
2. Beside **Approval**, press **Change**, then **Turn on**.

Then whoever makes a plan cannot apply it, owners included. Another person opens
the stack and presses **Approve**. **Turn off** asks for the owner password, or
**Sign in again**.

![A deploy that waits for a second person](shot:approval)

Approval covers deploy, update, go back, recover, jobs, down, teardown, restore
and accepting data. Stop, start and restart need no second person.

A token can plan but never approve. Git auto-deploy and triggers plan and wait.
Such a plan can be approved by anyone who has not changed the files, variables,
secrets or target since the last approved deploy.

While approval is on, you cannot delete the stack, give it an update rule or
[move it with its data](/stacks/move/).

It checks who planned, not who wrote the change, and an owner can turn it off.
Your local password and your provider account count as two people. If only the
local owner can sign in, you can never apply your own plans.

[Alerts](/automation/alerts/) can tell you that a deploy waits for approval.
