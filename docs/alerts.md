# Alerts

**Settings → Alerts** sends a short message when something needs you: to
[ntfy](https://ntfy.sh), Pushover, Discord, Slack or a plain webhook. Alerts
need `--webhooks-enabled`; changing destinations needs a browser session, and
`GET /api/alerts` lists them without their keys.

| Kind | Address | Key |
|---|---|---|
| ntfy | topic address | access token, optional |
| Pushover | user key | API token |
| Discord, Slack | incoming webhook URL | none |
| Webhook | your URL | bearer token, optional |

A webhook gets `{title, message, link, alerts: [{kind, stack, host, message, link}]}`.
**Send a test** sends one message at once and says why it failed.

Addresses follow the [webhook rules](webhooks.md#outgoing-events): HTTPS only,
and a private address (ntfy at home) needs `--webhooks-allow-private-cidr`.

## What is told

On by default: a deploy failed or its outcome is unknown (a partly failed deploy
counts as failed), an update was rolled back, a paired host is gone for five
minutes and is back, a backup failed (a stack's or Brine's own), a snapshot
save failed, a scheduled run was skipped, an automatic deploy (Git, trigger or
[update rule](deploying.md#updates-by-themselves)) is waiting for you: refused
before anything was sent, with the reason's word as the page shows it. A trigger
refused because [an agent wrote the
source](security.md#agents) is told whatever its action, a stop with the words that the
app keeps running. Optional: successful deploys.

A message has names and fixed words, never output, variables or secrets, and
links to the page at the address you used when you saved the destination.

- One failure is told once until it changes or something succeeds.
- A waiting automatic deploy is told once for each stack and reason, until a
  deploy succeeds. A reason that passes by itself (stack or host busy, host
  away or not ready, a failed pull) is told only when it is still there ten
  minutes later.
- Alerts that come within 30 seconds are one message.
- A failed send is tried up to 8 times over about an hour, also across
  restarts. A refusal (most `4xx`) is not tried again. The destination shows the
  last failure here and in Needs attention. It never affects a deploy.

A destination whose saved data cannot be read is skipped and shown here and in
Needs attention: delete it and add it again.

## Keys

Keys, and the Discord and Slack addresses, are never shown again. They are
encrypted in `<data-dir>/webhooks`, files 0600, with the encryption key beside
them. As with saved Git tokens, **a backup of Brine holds them**, so keep
backups private and revoke the keys if one leaks.
