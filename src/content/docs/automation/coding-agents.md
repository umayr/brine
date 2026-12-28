---
title: Coding agents
description: Let a coding agent read your stacks and propose changes that you review and deploy.
---

An agent such as Claude Code or Codex can read the stacks you choose and leave a
**draft**. It cannot deploy, start, stop or remove anything.

## Make its token

1. Open **Settings → API tokens** and choose the role **Agent**.
2. Choose the stacks. A stack that comes from Git it can only read.
3. Tick only what it needs under **It may also**: read logs, read variables'
   values, propose new stacks. All are off at first.
4. Set the end, type your password and press **Create**.

:::danger
With variables' values, an agent can learn every value its stack files may read.
Anything secret typed into a recipe is read with the file, with or without this.
:::

Without values, an agent can still confirm a guess of one, 20 times an hour for
each stack. Keep short secrets out of variables.

## Connect it

Open **Settings → Agents**, switch on **MCP server** and the tools it needs, type
your password and save. **Connect an agent** then shows the address and the
command:

```sh
claude mcp add --transport http brine https://brine.example.com/mcp \
  --header "Authorization: Bearer YOUR_TOKEN"
```

![Settings, Agents](shot:agent-access)

The tools are **Read the guide**, **List stacks**, **Read a stack**, **Read logs**,
**Check a draft**, **Save a draft** and **Plan a draft**. A client that only signs
in through a browser cannot connect.

The same calls exist under `/api/agent/`, also when the MCP server is off. To stop
an agent, revoke its token.

## Review a draft

Open the draft from the link the agent gives, or from the stack.

1. Read **Look at this first**: lines that can behave differently later.
2. Read the **Check** and every changed line under **Files**.
3. Press **Accept** or **Discard**.

**Accept** only saves the files. Then press **Plan** on the stack, read it and
**Apply**. A draft ends after 14 days.

:::caution
Until your own **Apply** succeeds, schedules, triggers, runs, backups and the API
are refused for that stack. A scheduled stop then leaves the app running.
:::

Your **Stop**, **Down** and delete of the whole stack still work. Putting the old
files back also ends the hold.

Where a stack [needs a second person](/access/people/#need-a-second-person), the
token's maker and whoever accepted both count as authors.

## Limits

- Logs can hold private data, and text in them can try to steer the agent.
- A check can use about 2.5 GB of memory for a moment. Leave that much free.
- A check is given stand-ins unless the token may read values. A draft that reads
  variables is then planned only for you.
- Drafts and MCP settings are not in [Brine's backups](/backups/brine/). The
  server is off after a restore.
