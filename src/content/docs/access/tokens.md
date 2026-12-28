---
title: API tokens
description: Make a token for a script, the command line or a coding agent, and limit what it can do.
---

A token lets a program use Brine without your password. Give each program its own,
with the least it needs.

## Make a token

1. Open **Settings → API tokens**.
2. Type a **Name**: lowercase letters, digits, dots, hyphens and underscores.
3. Choose a **Role**.
4. Set **Ends after**, in days: 90 at first, 365 at most.
5. Type your password and press **Create**.

![Making a limited token](shot:tokens)

The token is shown once. Send it as `Authorization: Bearer <token>`. Read it from
a file or an environment variable, never type it into a command that your shell
keeps in its history.

| Role | Can |
|---|---|
| **Viewer**, **Deployer**, **Owner** | What that [role](/access/people/#roles) may, through the [API](/reference/api/) |
| **Limited** | Only the stacks you choose, with one right below |
| **Agent** | Read chosen stacks and leave [drafts](/automation/coding-agents/), without deploying |

## Limited tokens

Use this kind for scripts and the [command line](/automation/command-line/).
Choose stacks, or **All stacks, later ones too**, and what it may:

| It may | Allows |
|---|---|
| **Read what is running, logs and results** | Stacks, containers, logs, results, found updates, snapshots, backups and runs |
| **Also plan, which shows values, and check for updates** | Plan, which replaces a waiting plan, and check for newer images |
| **Also deploy, update, start, stop, restart and run jobs** | Apply a plan and do those actions |

It never reads files, variables, secrets, settings, hosts, images or the audit
log, and never approves. A stack that you delete and make again is not in the
token.

## Your tokens and others

People who sign in through a provider make their own, up to their role, within ten
minutes of signing in there. Such a token works only while its person is enabled
and has signed in within 30 days.

A token never does more than its maker may now. The list shows each token's end
and, for limited ones, when it was last used. **Revoke** stops one at once. You
revoke your own; an owner revokes anyone's. A new password does not revoke them.

An owner can set **Default end** for new tokens.

:::caution
A restored [backup of Brine](/backups/brine/) brings revoked tokens back. Revoke
them again after a restore.
:::

## The API token

Brine also has one **API token** with the owner's power. Brine prints it on the
first start. A new password does not change it, and it needs no second factor.

Get a new one under **Settings → General → API access → Regenerate**; the old one
stops at once. If `--api-token` or `BRINE_API_TOKEN` sets it, change it there.

It can deploy, stop, tear down and delete. It cannot change sign-in, people,
hosts, webhooks or saved logins, and cannot open a console. Those need you in a
browser.
