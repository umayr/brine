---
title: Webhooks and schedules
description: Start stack actions on a schedule, from a signed request or a Git push, and receive Brine's events.
---

**Incoming** triggers run an action on a stack. **Outgoing** endpoints tell your
own service what happened. Both are under **Settings → Webhooks**. It is on at
first and needs sign-in.

The switch there is also for [alerts](/automation/alerts/) and for
[starting apps again](/stacks/keep-running/). While it is off, Brine sends and
starts nothing, and keeps your setup.

![Settings, Webhooks with a trigger and a schedule](shot:webhooks)

## Add a trigger

1. Open **Settings → Webhooks → Incoming** and press **Add trigger**.
2. Type a **Name**, choose the **Stack** and the **Action**.
3. For a schedule, set **Daily at** and **Time zone**. Leave **Daily at** empty for
   a signed webhook.
4. Set **Ends**, in UTC, if the trigger should stop working on a date.
5. Press **Save** and confirm. For a webhook, copy the address and the secret,
   which is shown once.

| Action | Does |
|---|---|
| **plan** | Records what a deploy would change. Writes secret files to the host |
| **deploy** | Deploys with the images already there, pulling missing ones (all with `pullPolicy = "always"`) |
| **update** | Fetches newer images and deploys, saving data first. Skips a stopped stack |
| **start**, **stop**, **restart** | As on the stack's page, where the host supports it |
| **Git sync** | Pulls only. Blocked by uncommitted edits to tracked files |
| **Git push** | Runs the stack's auto-deploy when GitHub, Forgejo or Gitea reports a push |

A trigger never takes a stack down, and runs only on the host it was made for.
Brine does not retry a refused action; it shows in **Activity**. A deploy may
replace a review that you have open.

A scheduled action may start up to an hour late. If Brine was down at that time,
it runs only if Brine is back within the hour.

## Send a signed request

The body holds only an ID that you choose. The signature is HMAC-SHA256 of the
timestamp, a dot and the body, keyed with the secret's text.

```sh
body='{"id":"release-42"}'
ts=$(date +%s)
sig=$(printf '%s.%s' "$ts" "$body" |
  openssl dgst -sha256 -hmac "$SECRET" | sed 's/^.* //')
curl https://brine.example.com/hooks/TRIGGER_ID \
  -H 'Content-Type: application/json' \
  -H "Brine-Timestamp: $ts" -H "Brine-Signature: v1=$sig" \
  -d "$body"
```

The answer is `202` with a record of the request. If you send the same ID again,
with a new timestamp and signature, you get the record and nothing runs. Your
clock may be off by five minutes. A trigger takes 5 requests a minute unless you
change **Requests a minute**.

## Git push

Turn on [auto-deploy](/stacks/git/) first. Add a trigger with **Git push**. In the
repository's webhook settings, add its address and secret, with content type
`application/json` and push events only. The stack's Git URL must use the host
name that GitHub, Forgejo or Gitea sends.

## Requests with no known result

Such a request holds its stack: its triggers and schedules do not run. Check the
host, then open **Incoming → Unresolved requests** and press **Release the
stack**. This retries nothing.

## Send events to your service

1. Under **Outgoing**, press **Add endpoint**.
2. Set **Name**, **Address**, **Stacks** and **Tell it when**.
3. Press **Save** and copy the secret.

The address must use HTTPS. For a private network, start Brine with
`--webhooks-allow-private-cidr`. A loopback address is never allowed.

Each event carries `Brine-Event-ID`, `Brine-Delivery-ID`, `Brine-Timestamp` and
`Brine-Signature`, signed as above with the endpoint's secret. Check the signature
on the raw bytes, and the time. Ignore an event ID that you have seen: an event
can arrive twice and out of order.

Only a 2xx answer counts. Events never carry files, values, secrets or logs.
**Deliveries** shows what was sent. A new address for an endpoint makes a new
secret.
