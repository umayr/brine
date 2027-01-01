---
title: Connect a coding agent
description: Let a coding agent read your stacks and propose changes that you review and deploy.
---

Let Claude Code or Codex propose changes that you review and deploy.

The agent reads stacks you choose and leaves a **draft**. With the token below, it cannot deploy, start, stop or remove anything.

## Make its token

:::danger
With variables' values, an agent can learn every value its stack files may read. A secret typed into a recipe is read with the file, even without them.
:::

1. As an owner, open **Settings → API tokens** and choose the role **Agent**.
2. Choose the stacks.
3. Under **It may also**, tick only what it needs. All are off at first.
4. Set the end, type your password and press **Create**.

Without values, an agent can still test guesses of one. Keep short secrets out of variables. Logs can hold private data, and their text can try to steer the agent.

## Connect it

1. Open **Settings → Agents**, switch on **MCP server** and the tools it needs.
2. Type your password and save.
3. Run the command that **Connect an agent** shows. For Claude Code:

   ```sh
   claude mcp add --transport http brine https://brine.example.com/mcp \
     --header "Authorization: Bearer YOUR_TOKEN"
   ```

The token stays in your shell history and client settings. Never paste it into a chat or commit it. To stop an agent, revoke the token.

## Review a draft

:::caution
After **Accept**, schedules, triggers, routines, backups and the API are refused for the stack until your own **Apply** succeeds. A scheduled stop then leaves the app running.
:::

A [proposal from a person](/access/people/#propose-a-change) is reviewed the same way.

1. As an owner, open the draft from the agent's link or the stack.
2. Read **Look at this first**: lines that can behave differently later.
3. Read the **Check** and every changed line under **Files**.
4. Press **Accept** or **Discard**. **Accept** only saves the files.
5. Press **Plan** on the stack, read it and press **Apply**.

<details>
<summary>What the agent can do</summary>

A stack that comes from Git it can only read. **It may also** offers read logs, read variables' values and propose new stacks. It can test guesses of a value up to 20 times an hour for each stack.

The tools are **Read the guide**, **List stacks**, **Read a stack**, **Read logs**, **Check a draft**, **Save a draft**, **Plan a draft** and **What needs attention**. The last is off until an owner switches it on, and tells only of the token's stacks.

</details>

<details>
<summary>Your client cannot connect, or you use another one</summary>

A client that can only sign in through a browser cannot connect. **Connect an agent** also shows the address. The same calls exist under `/api/agent/`, also when the MCP server is off.

The MCP server is off after you restore Brine. Drafts and MCP settings are not in [Brine's backups](/backups/brine/).

</details>

<details>
<summary>A draft or stack behaves unexpectedly</summary>

A draft ends after 14 days. Your **Stop**, **Down** and delete of the whole stack work even before **Apply**. Putting the old files back also lifts the block.

If a stack [needs a second person](/access/people/#need-a-second-person), the token's maker and whoever accepted both count as authors.

A check can use about 2.5 GB of memory for a moment, so leave that free. Unless the token may read values, a check uses made-up ones. A draft that reads variables is then planned only for you.

</details>
