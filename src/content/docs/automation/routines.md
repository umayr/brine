---
title: Run stacks in order
description: Make a routine of steps over several stacks, plan it, and run it in order.
---

Update, restart or back up several stacks, one after the other.

:::caution
Stacks already done are not rolled back when a later one fails.
:::

## Make a routine

1. Open **Routines → New routine** and type a **Name**.
2. For each step, choose an action, then the stacks in order.
3. Press **Save**.

A **Back up** step needs a stack with a [`snapshot` block](/backups/data/) or a backup job.

## Plan and run

1. Press **Plan**. It changes nothing, though an update pulls images.
2. Read what each stack would do.
3. Press **Run**.

If Brine refuses one stack, you cannot run the plan. Some stacks cannot be [rolled back](/stacks/going-back/), such as apps behind a VPN container. Their plan says so. Press **Stop** to send nothing more. What is under way ends by itself.

![A routine with its steps](shot:routines)

## After a failure

Choose per step what follows:

| Choice | What happens |
|---|---|
| **Stop**, as at first | The run ends **failed** |
| **Continue** | Goes on to the next stack |
| **Ask** | Waits for you, however long |

With **Ask**, press **Try again**, **Skip** or **Stop**. An [alert](/automation/alerts/) can tell you that it waits.

![A run that waits for an answer](shot:routine-asks)

To finish a run that ended early, press **Continue**, then **Run**.

## Set a schedule

Under **Schedule**, choose the day, time and time zone, then press **Save**. Only an owner can, in a browser. If Brine is off at that time, the run still starts up to an hour late. If the last run is not over, the new one is **Skipped**.

<details>
<summary>Start it by a webhook</summary>

1. Turn on **Settings → Webhooks**.
2. Open the routine's **Edit** and press **Add webhook**.
3. Copy the address and the secret. Brine shows them once.
4. Post `{"id":"your-id"}`, signed as for a [stack's webhook](/automation/webhooks/#send-a-signed-request).

The same `id` starts no second run.

</details>

<details>
<summary>Write it in the settings file</summary>

Name it under `routines` in the [settings file](/reference/settings-file/). You cannot change it in Brine then.

```pkl title="brine.pkl"
amends "brine:settings"

routines {
  ["Nightly backups"] {
    schedule { at = "03:30"; zone = "UTC" }
    steps {
      new { backup { "local/photos"; "local/notes"; "nas/media" } }
      new { job { "nas/offsite/copy" }; onFailure = "ask" }
    }
  }
}
```

If you change its steps, a run under way ends **interrupted**.

</details>

<details>
<summary>If Brine restarts during a run</summary>

Brine goes on with the run if the last step began or ended within the hour. Otherwise the run ends **interrupted**: press **Continue**. A run that waits for your answer keeps waiting. If you started it, you must still be allowed to deploy each stack.

</details>

<details>
<summary>Stopped stacks and unknown outcomes</summary>

An update leaves a stopped stack **Skipped**, unless an earlier step of the routine stopped it. Then the update starts it.

If nobody can tell how a stack's step ended, the run does nothing more to that stack. Look at it first.

</details>
