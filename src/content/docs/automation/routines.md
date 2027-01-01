---
title: Run stacks in order
description: Make a routine of steps over several stacks, planned first and run in order.
---

Run steps over several stacks, in order.

:::caution
A run stops at a step that fails, is refused, needs a second person or ends unknown. Stacks already done are not rolled back.
:::

## Make a routine

1. Open **Routines → New routine**.
2. Type a **Name**.
3. For each step, choose an action and stacks in order. Actions: **Deploy**, **Update**, **Restart**, **Stop**, **Start**, **Back up**, **Job**.
4. Press **Save**.

It keeps its own stacks, even if a group changes. A **Back up** step needs a [backup](/backups/daily/) of the stack.

## Plan and run

1. Press **Plan**. It changes nothing, but an update pulls images.
2. Press **Run**. Only who planned it can start it.

If one stack is refused, the run cannot start. Press **Stop** to send nothing more; what is in flight ends by itself.

![A routine with its steps](shot:routines)

## After a failure

| Choice | What happens |
|---|---|
| **Stop** (default) | Sends nothing more. The run ends **failed**. |
| **Continue** | Goes on to the next stack and step. After an unknown outcome or a wait for a second person, never that stack again. |
| **Ask** | Waits for a person: **Try again** plans the stack again and sends it if unchanged, **Skip** goes on (the run ends **failed**), **Stop** ends it **stopped**. |

A failed, stopped or interrupted run shows **Continue**. Press it, then **Run**, to plan the rest. Only the newest run of an unchanged routine can be continued. A stack whose outcome is unknown is refused.

## Set a schedule

Under **Schedule**, choose **Daily** or a weekday, a time and a time zone, then **Save**. Only an owner in a browser can change a schedule or webhook. A run up to an hour late still starts; a later one, or one while another runs, shows **Skipped** and can [alert](/automation/alerts/).

<details>
<summary>Start it by a webhook, or name it in the settings file</summary>

Open **Edit** or **Webhook**, then press **Add webhook**. Copy the address and secret, shown once. It needs **Settings → Webhooks** on. Post `{"id":"your-id"}`, signed with the secret as for a [stack's webhook](/automation/webhooks/#send-a-signed-request). It runs every step without a plan; the same `id` starts no second run, and a run under way or asking refuses it.

Name it under `routines` in the [settings file](/reference/settings-file/). It replaces a saved routine of that name and cannot be changed in Brine. Add `onFailure = "continue"` or `"ask"` to a step if needed.

```pkl title="brine.pkl"
amends "brine:settings"

routines {
  ["Nightly backups"] {
    schedule { at = "03:30"; zone = "UTC" }
    steps {
      new { backup { "local/photos"; "local/notes"; "nas/media"; "nas/mail" } }
      new { job { "nas/offsite/copy" } }
    }
  }
}
```

</details>

<details>
<summary>If Brine restarts, or an update finds a stopped stack</summary>

A run that was planning ends **interrupted**. A hand-started run goes on if whoever started it may still deploy each stack; a scheduled or webhook run goes on. A waiting run asks again.

An update leaves a stopped stack **Skipped**, unless the routine stopped it itself earlier. Then it updates it and brings it up. A crashed stack is updated. An update rolls back a failed step where the host can, removes no service and deletes no expired saved data.

</details>
