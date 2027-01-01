---
title: Get alerts
description: Get a message by ntfy, Pushover, Discord, Slack, e-mail or webhook when something needs you.
---

Get a message when an app breaks or a deploy fails.

## Add a destination

1. Open **Settings → Alerts**.
2. Under **Add a destination**, choose the **Kind** and type a **Name**.
3. Fill in its fields.
4. Under **Tell me when**, tick what you want.
5. Press **Add**, then **Test**.

![Settings, Alerts with one destination](shot:alerts)

| Kind | You give |
|---|---|
| **ntfy** | Topic address, access token if any |
| **Pushover** | User key and API token |
| **Discord**, **Slack** | Incoming webhook URL |
| **E-mail** | Mail server, sender, recipients, user name and password if any |
| **Webhook** | Your URL, access token if any |

## Use a receiver at home

An address must use HTTPS and be public. For your own network, switch on **On this machine or a private network**. With `http://`, the message and token then travel unencrypted.

If Brine runs in a container, use the host's address, not `localhost`.

## If nothing arrives

The destination shows **Not delivered** and why. Brine tries up to 8 times over about an hour, unless the receiver refuses.

## Turn off a warning

Under **Needs attention** on **Settings → Alerts**, switch off **No backup**, **Changed outside Brine**, **Disk full**, **Trigger expired** or **Not now for a day**. A destination's **Disk full** and **Not now for a day** alerts are still sent.

For a single message, press [**Hide**](/start/getting-around/#put-a-message-aside) on it.

<details>
<summary>Which messages you get</summary>

On at first:

- a deploy failed, or its outcome is unknown;
- an app broke, and is fine again;
- an app has said not now for a day;
- an update was rolled back;
- a host, or Brine's own engine, is gone for 5 minutes, and is back;
- a job failed, its outcome is unknown, or a deploy stopped it and it did not start again;
- a disk is 90% full, until it is below 88%;
- a backup failed or is overdue;
- a snapshot save failed;
- a scheduled run was skipped;
- a [scheduled job](/stacks/scheduled-jobs/) or save was missed;
- a move of a stack waits for you;
- an automatic deploy is waiting for you;
- a [routine](/automation/routines/#after-a-failure) asks what to do.

A disk alert needs [**Metrics history**](/automation/metrics/#see-charts). A destination that you saved keeps its ticks: press **Edit** to tick **A job failed**, **A scheduled job or save was missed**, **A disk is 90% full**, **A routine asks what to do** and **An app has said not now for a day**.

Off at first: successful deploys, deploys waiting for approval, newer images, later versions and pinned images behind their tag.

To limit a destination to some stacks or groups, use **About**. It then hears nothing about hosts or Brine itself.

</details>

<details>
<summary>You expected a message about an app</summary>

An app is broken when a container stays unhealthy, restarting or crashed for two minutes. Brine says it is fine again after five quiet minutes. The same choice covers an app that [waits for its storage](/stacks/keep-running/), or stays unhealthy after a restart.

Containers that you stopped, or that are in none of your stacks, send nothing. Alerts within 30 seconds arrive as one message.

A message holds names and a short reason, never output or secrets. It links to Brine at the address you used when you saved the destination.

</details>

<details>
<summary>You send to Gotify</summary>

Choose **Webhook** with `https://gotify.example.com/message`, and an application token as the access token. Give that application a priority above 0, or phones show nothing.

</details>

<details>
<summary>You send e-mail</summary>

Under **Connection**, choose the **Encryption**: **STARTTLS** (port 587), **TLS from the start** (465) or **None** (25). The server's certificate must be valid. Use **None** only for a server on your network that asks for no password.

The server must accept `AUTH PLAIN`. If you change the server, port or encryption, type the password again.

</details>
