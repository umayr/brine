---
title: Schedules and webhooks
description: Start stack actions on a schedule, from a signed request or a Git push, and receive Brine's events.
---

Run stack actions on a schedule or request, and receive events. To run several stacks in order, make a [routine](/automation/routines/).

Set up both under **Settings → Webhooks**.

![Settings, Webhooks with a trigger and a schedule](shot:webhooks)

## Add a trigger

1. Open **Settings → Webhooks → Incoming** and press **Add trigger**.
2. Type a **Name**, choose the **Stack** and the **Action**.
3. For a schedule, set **Daily at** and **Time zone**. For a webhook, leave **Daily at** empty.
4. Press **Save** and confirm.
5. For a webhook, copy the address and the secret. The secret is shown once.

| Action | Does |
|---|---|
| **plan** | Records what a deploy would change. Writes secret files to the host |
| **deploy** | Deploys with the images already there, pulling missing ones (all with `pullPolicy = "always"`) |
| **update** | Fetches newer images and deploys, saving data first. Skips a stopped stack |
| **start**, **stop**, **restart** | As on the stack's page, where the host supports it |
| **Git sync** | Pulls only. Blocked by uncommitted edits to tracked files |
| **Git push** | Runs the stack's auto-deploy when GitHub, Forgejo or Gitea reports a push |

## Send a signed request

Sign the timestamp, a dot and the body with HMAC-SHA256. The body holds only an ID that you choose.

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

## Deploy on a Git push

1. Turn on [auto-deploy](/stacks/git/).
2. Add a trigger with **Git push**.
3. In the repository's webhook settings, add its address and secret.
4. Choose content type `application/json` and push events only.

## Send events to your service

1. Under **Outgoing**, press **Add endpoint**.
2. Set **Name**, **Address**, **Stacks** and **Tell it when**.
3. Press **Save** and copy the secret.

The address must use HTTPS. In your service, check each event's signature before you act.

<details>
<summary>A trigger does not run</summary>

A webhook needs **Settings → Webhooks** on, as at first. Triggers and schedules need sign-in. A scheduled action may start up to an hour late. If Brine was down then, it runs only if Brine is back within the hour.

A request with no known result holds its stack's triggers. Check the host, open **Incoming → Unresolved requests** and press **Release the stack**. This retries nothing. A refused action is not retried; **Activity** shows it.

A trigger runs only on the host it was made for, and never takes a stack down. A deploy may replace a review that you have open.

</details>

<details>
<summary>A request or a Git push is refused, or you want an end date</summary>

The answer to a request is `202` with a record of it. The same ID again, newly signed, returns that record and runs nothing. Your clock may be off by five minutes. A trigger takes 5 requests a minute unless you change **Requests a minute**.

The stack's Git URL must use the host name that GitHub, Forgejo or Gitea sends. Set **Ends**, in UTC, to stop a trigger on a date.

</details>

<details>
<summary>Check an event, or send to your own network</summary>

Each event carries `Brine-Event-ID`, `Brine-Delivery-ID`, `Brine-Timestamp` and `Brine-Signature`, signed as above with the endpoint's secret. Check the signature on the raw bytes, and the time. Ignore an event ID that you have seen: events can arrive twice and out of order.

Only a 2xx answer counts. Events never carry files, values, secrets or logs. **Deliveries** shows what was sent. A new address makes a new secret.

For a private network, start Brine with `--webhooks-allow-private-cidr`. A loopback address is never allowed.

</details>

<details>
<summary>You want to stop webhooks</summary>

Turn **Settings → Webhooks** off. Brine then sends no events and refuses signed requests, and keeps your setup. Schedules, backups, update rules, [alerts](/automation/alerts/) and [starting apps again](/stacks/keep-running/) go on.

</details>
