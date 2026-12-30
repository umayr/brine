---
title: Deploy while a job runs
description: Choose whether a deploy waits for a running job or stops it and starts it again.
---

Decide what happens to a running job when you deploy.

Brine asks only if the deploy touches what the job uses, such as its database or a shared volume. Other deploys go on beside it.

## Answer the question

Press **Apply** as usual. If a job is in the way, Brine names it and asks.

| Press | What happens |
|---|---|
| **Wait for it** | The deploy starts by itself when the job ends |
| **Restart job** | The job stops, the stack deploys, and the job starts again from the beginning |
| **Cancel** | Nothing changes |

For **Stop**, **Down** and **Teardown** the button is **Stop job**. The job does not start again.

You can close the page while a deploy waits. The stack's **Overview** shows **Waits for job** and its name. Press **Cancel** there to end the wait.

You can still press **Plan**. The new plan replaces the waiting deploy only when you apply it.

## Decide it in the recipe

Set `onDeploy` on the job:

```pkl
jobs {
  ["sync"] {
    image = "docker.io/library/alpine:3.22"
    command { "sh"; "/scripts/sync.sh" }
    trigger = "manual"
    onDeploy = "wait"
  }
}
```

| `onDeploy` | When you deploy | When Brine deploys by itself |
|---|---|---|
| `"ask"` (default) | Brine asks | It waits |
| `"restart"` | The job restarts | The job restarts |
| `"wait"` | You can only wait | It waits |

Use `"wait"` for a job that must not be cut off or run twice, such as a backup.

## Fix what can go wrong

| You see | Do |
|---|---|
| **Not deployed**, with a reason | Press **Plan** and deploy again |
| **not started again** on the **Jobs** tab | Open the job for the reason, then press **Run now** |
| **Skip this commit** | A Git deploy waits. Press it to leave that commit out until a newer one comes |
