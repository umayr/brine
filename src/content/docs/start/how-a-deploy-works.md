---
title: How a deploy works
description: The ideas behind every change in Brine, from the files you save to the result on your host.
---

Every change goes the same way: you save, you make a plan, you apply it, and Brine tells you the result.

## Source and target

The **source** is where the stack's files come from. It is either the **Workspace**, files that Brine keeps and you edit in the browser, or a [Git repository](/stacks/git/).

The **target** is the machine that runs the containers: Brine's own host, or [another host](/hosts/add/). The stack's page shows both when you press its name.

Saving a file deploys nothing. It only changes the source.

## Plan, then apply

**Plan** asks the target what a deploy would change, and runs checks there, such as whether a port is free. Nothing changes.

**Apply** carries out the plan you read, and only that. If the files or variables changed after the plan, nothing is sent and you plan again.

A failed check turns **Apply** off. [Plan and deploy](/stacks/deploy/) explains the review.

## Outcomes

| You see | What is on the host |
|---|---|
| **Deployed** | What the plan showed |
| **Deploy failed, nothing changed** | What was there before |
| **Deploy failed, rolled back** | The old containers again. Data is not restored |
| **Deploy failed**, with what broke | New containers may stay. Open the line to see each one |
| **Deploy cancelled** | It stopped part way. Open the line to see what is left |
| **Deploy outcome unknown** | Brine cannot tell |

**Rollback** puts replaced containers back when a new one does not become ready. It is on by default. It can only wait for health if your stack file has a health check.

:::caution
A rollback never restores data. What the new version wrote to a volume stays there, and the old version may not read it.
:::

## Unknown

A power cut or a lost connection can leave a deploy with no answer. Brine does not call that a success or a failure, and it never sends the request again.

The stack is blocked until you look at the host and press [**Unblock**](/stacks/deploy/#unknown-outcome).

## When the page says something differs

| Line | Meaning |
|---|---|
| **Changes not deployed** | Your files or variables are newer than the last deploy that succeeded |
| **Changed outside Brine** | Something on the host no longer matches the last deploy |

Plan to see the difference. Applying makes the host match the source again.
