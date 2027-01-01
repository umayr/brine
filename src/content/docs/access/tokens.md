---
title: Make an API token
description: Make a token for a script, the command line or a coding agent, and limit what it can do.
---

Give each script or agent its own token, with the least it needs.

## Make a token

1. Open **Settings → API tokens**.
2. Type a **Name**: lowercase letters, digits, dots, hyphens and underscores.
3. Choose a **Role**.
4. Set **Ends after**, in days: 90 at first, 365 at most.
5. Type your password, or press **Sign in again** if you came in through a [provider](/access/provider/). Then press **Create**.
6. Copy the token. It is shown once.

![The form for a new API token](shot:tokens)

Send it as `Authorization: Bearer <token>`. Read it from a file or variable, never from a command in your shell history.

| Role | Can |
|---|---|
| **Viewer**, **Deployer**, **Owner** | What that [role](/access/people/#roles) may, through the [API](/reference/api/) |
| **Limited** | Only the stacks you choose, with one right below |
| **Agent** | Read chosen stacks and leave [drafts](/automation/coding-agents/), without deploying |

**Revoke** stops a token at once. A new password does not revoke it.

:::caution
A restored [backup of Brine](/backups/brine/) brings revoked tokens back. Revoke them again after a restore.
:::

## Limited tokens

Use this kind for scripts and the [command line](/automation/command-line/). Choose stacks, or **All stacks, later ones too**, and a right:

| It may | Allows |
|---|---|
| **Read what is running, logs and results** | Stacks, containers, logs, results, found updates, snapshots, backups and routines |
| **Also plan, which shows values, and check for updates** | Plan, which replaces a waiting plan, and check for newer images |
| **Also deploy, update, start, stop, restart and run jobs** | Apply a plan and do those actions |

It never reads variables, secrets, settings, hosts, images or the audit log, and never approves. It reads files only one way: a token that may plan can [clone its stacks with Git](/stacks/git-access/).

## The API token

Brine also has one **API token** with the owner's power. It needs no second factor, and a new password does not change it. Brine prints it on the first start.

To replace it, press **Settings → General → API access → Regenerate**.

<details>
<summary>People who sign in through a provider</summary>

They make their own tokens, up to what they may do, within ten minutes of signing in there. Such a token works only while its person is enabled and has signed in within 30 days. A token never does more than its maker may now.

</details>

<details>
<summary>Manage the token list</summary>

The list shows each token's end and, for limited ones, when it was last used. You revoke your own; an owner revokes anyone's. An owner can set **Default end** for new tokens. A stack that you delete and make again is not in a limited token.

</details>

<details>
<summary>What the API token cannot do</summary>

It can deploy, stop, tear down and delete. It cannot change sign-in, people, hosts, webhooks or saved logins, and cannot open a console. Those need you in a browser.

If `--api-token` or `BRINE_API_TOKEN` sets it, change it there. **Regenerate** stops the old one at once.

</details>
