---
title: How a deploy works
description: Save, plan, apply, and read the result.
---

Every change takes the same four steps.

1. **Save** your files. Nothing is deployed.
2. **Plan.** Brine asks the host what would change and checks it, for example that a port is free. Nothing is deployed.
3. **Apply.** Brine does what the plan said, and only that. If your files changed since, plan again.
4. **Read the result.**

## Read the result

| You see | On the host |
|---|---|
| **Deployed** | What the plan showed |
| **Deploy failed, nothing changed** | What was there before |
| **Deploy failed, rolled back** | The old containers again |
| **Deploy failed** or **Deploy cancelled** | Some new containers may stay. Open the line to see which |
| **Deploy outcome unknown** | Brine cannot tell. Look at the host, then press [**Unblock**](/stacks/deploy/#unknown-outcome) |

:::caution
A rollback brings back containers, never data. What the new version wrote stays.
:::

Give each service a [health check](/recipes/fields/#health-check). Without one, Brine only sees that the container started.

## Two words to know

- The **source** is where the files are: in Brine's **Workspace**, or in [Git](/stacks/git/).
- The **target** is the host that runs the containers.

Press a stack's name to see both.

## When they differ

| You see | It means |
|---|---|
| **Changes not deployed** | You changed files or variables since the last deploy |
| **Changed outside Brine** | Someone changed the containers on the host |

Press **Plan** to see the difference, and apply to make the host match your files.
