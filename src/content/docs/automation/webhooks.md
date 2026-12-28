---
title: Webhooks and schedules
description: Start stack actions on a schedule, from a signed request or a Git push, and receive Brine's events.
---

**Incoming** triggers run an action on a stack. **Outgoing** endpoints tell your
own service what happened. Both are under **Settings → Webhooks**, which is on at
first and needs sign-in. Switched off, nothing is sent or started, and your setup
stays.

![Settings, Webhooks with a trigger and a schedule](shot:webhooks)

## Add a trigger

1. Open **Settings → Webhooks → Incoming** and press **Add trigger**.
2. Type a **Name**, choose the **Stack** and the **Action**.
3. For a schedule, set **Daily at** and **Time zone**. Leave it empty for a signed
   webhook. Then copy the address and the secret, which is shown once.
4. Set **Ends** if it should stop working on a date (in UTC), and save.

| Action | Does |
|---|---|
| **plan** | Records what a deploy would change. Writes secret files to the host |
| **deploy** | Deploys with the images already there, pulling missing ones (all with `pullPolicy = "always"`) |
| **update** | Fetches newer images and deploys, saving data first. Skips a stopped stack |
| **start**, **stop**, **restart** | As on the stack's page, where the host supports it |
| **Git sync** | Pulls only. Blocked by uncommitted edits to tracked files |
| **Git push** | Runs the stack's auto-deploy when your forge says so |

A trigger never takes a stack down and runs only on the host it was made for. A
refused action is not retried and shows in **Activity**. Deploying may replace a
review you have open. There can be 100 triggers. Deleting a stack deletes its
triggers.

A scheduled time may start up to an hour late. A time missed while Brine was down
runs if it comes back within the hour, otherwise it is recorded as not run.

## Send a signed request

The body is exactly an ID of your own. The signature is HMAC-SHA256 of the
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

The answer is `202` with the request's record. The same body sent again reads the
record and runs nothing. Timestamps may be off by five minutes. A trigger takes 5
requests a minute unless you change **Requests a minute**.

## Git push

Turn on [auto-deploy](/stacks/git/) first. Add a trigger with **Git push**, then
add its address and secret in GitHub, Forgejo or Gitea: content type
`application/json`, push events only. The stack's Git URL must use the host name
the forge sends.

## Unknown requests

A request with no known result holds its stack. Check the host, then open
**Unresolved requests** and press **Release the stack**. This retries nothing.

## Send events to your service

Press **Add endpoint** under **Outgoing**, then set **Address**, **Stacks** and
**Tell it when**. The address must be HTTPS. For a private network, start Brine
with `--webhooks-allow-private-cidr`. Loopback is never allowed.

Events carry `Brine-Event-ID`, `Brine-Delivery-ID`, `Brine-Timestamp` and
`Brine-Signature`, signed as above. Check the signature on the raw bytes and the
time, and ignore an event ID you have seen: an event can arrive twice and out of
order.

Only a 2xx answer counts. Events never carry files, values, secrets or logs.

**Deliveries** shows what was sent. Changing an endpoint's address makes a new
secret.
