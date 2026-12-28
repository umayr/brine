---
title: Alerts
description: Get a message by ntfy, Pushover, Discord, Slack, e-mail or webhook when something needs you.
---

Brine can send a short message when an app breaks or a deploy fails.

## Add a destination

1. Open **Settings → Alerts**.
2. Under **Add a destination** choose the **Kind** and fill in its fields.
3. Under **Tell me when** tick what you want.
4. Press **Add**, then **Test**.

![Settings, Alerts with one destination](shot:alerts)

| Kind | You give |
|---|---|
| **ntfy** | Topic address, access token if any |
| **Pushover** | User key and API token |
| **Discord**, **Slack** | Incoming webhook URL |
| **E-mail** | Mail server, sender, recipients, login if any |
| **Webhook** | Your URL, bearer token if any |

Alerts need **Settings → Webhooks** to be on, as it is at first. Keys are never
shown again.

For Gotify, use **Webhook** with `https://gotify.example.com/message` and an
application token. Give that application a priority above 0, or phones stay quiet.

## A receiver at home

Addresses must be HTTPS and public. For one on your network, switch on **On this
machine or a private network**. It may then use `http://`, which sends messages
and the token unencrypted. In a container, use the host's address, not
`localhost`.

## What you are told

On at first:

- a deploy failed or its outcome is unknown;
- an app broke, and is fine again;
- an update was rolled back;
- a host is gone for 5 minutes, and back;
- a backup or snapshot save failed;
- a scheduled run was skipped;
- an automatic deploy is waiting for you.

Off at first: successful deploys, deploys waiting for approval, newer images,
later versions and pinned images behind their tag.

The broken-app choice also covers an app that
[waits for its storage or stays unhealthy](/stacks/keep-running/). A message holds
names, never output or secrets, and links to Brine at the address you used when
you saved the destination.

An app is broken when a container stays unhealthy, restarting or crashed for two
minutes. Containers that you stopped, and containers outside your stacks, are not
told. The all-clear comes after five quiet minutes.

To limit a destination to some stacks or groups, use **About**. It then hears
nothing about hosts or Brine itself.

## E-mail

The **Connection** fields take **Encryption**: **STARTTLS** (port 587), **TLS from
the start** (465) or **None** (25). The certificate must be valid. Use **None**
only for a server on your network without a login.

The server must accept `AUTH PLAIN`. Change the server, port or encryption and you type the password
again.

## If nothing arrives

The destination shows **Not delivered** and why. Alerts within 30 seconds arrive as
one message. Brine tries a failed send up to 8 times over an hour, except when the
receiver refuses it. A failed alert never affects a deploy.
