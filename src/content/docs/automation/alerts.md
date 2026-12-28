---
title: Alerts
description: Get a message by ntfy, Pushover, Discord, Slack, e-mail or webhook when something needs you.
---

Brine can send a short message when an app breaks or a deploy fails.

## Add a destination

1. Open **Settings → Alerts**.
2. Under **Add a destination** choose the **Kind**, give it a **Name** and fill in
   its fields.
3. Under **Tell me when** tick what you want.
4. Press **Add**, then **Test**.

![Settings, Alerts with one destination](shot:alerts)

| Kind | You give |
|---|---|
| **ntfy** | Topic address, access token if any |
| **Pushover** | User key and API token |
| **Discord**, **Slack** | Incoming webhook URL |
| **E-mail** | Mail server, sender, recipients, user name and password if any |
| **Webhook** | Your URL, access token if any |

Alerts need **Settings → Webhooks** to be on, as it is at first. Brine never shows
keys and passwords again.

For Gotify, use **Webhook** with `https://gotify.example.com/message`, and an
application token as the access token. Give that application a priority above 0,
or phones show nothing.

## A receiver at home

An address must use HTTPS and be public. For a receiver on your network, switch on
**On this machine or a private network**. It may then use `http://`, which sends
the message and the token unencrypted. If Brine runs in a container, use the
host's address, not `localhost`.

## What you are told

On at first:

- a deploy failed, or its outcome is unknown;
- an app broke, and is fine again;
- an update was rolled back;
- a host is gone for 5 minutes, and is back;
- a backup or snapshot save failed;
- a scheduled run was skipped;
- a move of a stack waits for you;
- an automatic deploy is waiting for you.

Off at first: successful deploys, deploys waiting for approval, newer images,
later versions and pinned images behind their tag.

An app is broken when a container stays unhealthy, restarting or crashed for two
minutes. Brine says it is fine again after five quiet minutes. The same choice
tells you of an app that [waits for its storage](/stacks/keep-running/), or stays
unhealthy after a restart.

You hear nothing about containers that you stopped or that are in none of your
stacks. A message holds names, never output or secrets. It links to Brine at the
address you used when you saved the destination.

To limit a destination to some stacks or groups, use **About**. It then hears
nothing about hosts or Brine itself.

## E-mail

Under **Connection**, choose the **Encryption**: **STARTTLS** (port 587), **TLS
from the start** (465) or **None** (25). The server's certificate must be valid.
Use **None** only for a server on your network that asks for no password.

The server must accept `AUTH PLAIN`. If you change the server, port or
encryption, type the password again.

## If nothing arrives

The destination shows **Not delivered** and why. Brine tries a failed send up to 8
times over about an hour, but not when the receiver refuses it. Alerts that come
within 30 seconds arrive as one message. A failed alert never affects a deploy.
