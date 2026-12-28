# Alerts

**Settings → Alerts** sends a short message when something needs you: to
[ntfy](https://ntfy.sh), Pushover, Discord, Slack, [e-mail](#e-mail) or a plain
webhook. Alerts need [webhooks](webhooks.md) on; changing destinations needs a browser
session, and `GET /api/alerts` lists them without their keys.

| Kind | Address | Key |
|---|---|---|
| ntfy | topic address | access token, optional |
| Pushover | user key | API token |
| Discord, Slack | incoming webhook URL | none |
| E-mail | mail server | password, with a user name; both optional |
| Webhook | your URL | bearer token, optional |

A webhook gets `{title, message, link, alerts: [{kind, stack, host, message, link}]}`.
The alert of a [broken app](#an-app-broke) also has `services` and
`service_words`, the word for each service in the same order.
**Test** sends one message at once and says why it failed.

Addresses follow the [webhook rules](webhooks.md#outgoing-events): HTTPS only, and
public. For an ntfy or webhook receiver at home, switch on **On this machine or a
private network**. That one destination may then have a private or loopback
address, also with `http://`; messages and the token are then not encrypted on
the way. It is sent to such addresses only, redirects are not followed, and
cloud metadata addresses stay refused. The [audit log](audit-log.md) records it as
`private-network`. In a container, "this machine" is the container itself: use the
host's address. Webhook endpoints have no such choice.

[Gotify](https://gotify.net) takes the plain webhook: address
`http://HOST:PORT/message`, and an application token as the access token. Give that
application a default priority in Gotify: with 0, a phone shows nothing.

## E-mail

Brine hands the message to a mail server of yours. Enter the server, the user name
and password if it asks for them, the address to send from and up to 20 to send
to, with commas between. The subject says how bad it is and what it is about, or
how many alerts there are. The message is sent as a page, with one entry and
link for each alert, and as plain text.

The page takes the theme and accent colour of **Settings → Appearance** in the
browser you save the destination in; save it again after changing them. With the
theme on **System**, and for a destination of the settings file, it is light or
dark as the reader's mail program says, in Sage.

Under **Connection**:

- **Encryption**: STARTTLS (the default) or TLS from the start. The server's
  certificate has to be valid for the name you entered. **None** is only for a
  server on this machine or a private network that asks for no sign-in: a
  password goes unencrypted only to `localhost`, `127.0.0.1` or `::1`.
- **Port**: empty is 587 with STARTTLS, 465 with TLS and 25 with none.
- **On this machine or a private network**: the choice described above, for a
  mail server at home. A self-signed certificate is still refused, unless the
  system Brine runs on trusts it.

Sign-in uses `AUTH PLAIN`; a server that offers only other ways cannot be used.
A saved password is not shown again, and is dropped when the server, port or
encryption changes. The server's answers are never shown: a failure says that it
cannot be reached, that the certificate, sign-in, sender, recipient or message
was refused, or that it did not answer in time. A temporary refusal (`4xx`) is
tried again, a final one (`5xx`) is not. If some recipients are refused, the
others get the message once and the destination says so.

## What is told

On by default: [an app broke](#an-app-broke), a deploy failed or its outcome is unknown (a partly failed deploy
counts as failed), an update was rolled back, a paired host is gone for five
minutes and is back, a backup failed (a stack's or Brine's own), a snapshot
save failed, a scheduled run was skipped, a [move](moving-a-stack.md#with-brine) of a
stack waits for you (with failed deploys), an automatic deploy (Git, trigger or
[update rule](deploying.md#updates-by-themselves)) is waiting for you: refused
before anything was sent, with the reason's word as the page shows it. A trigger
refused because [an agent wrote the
source](security.md#agents) is told whatever its action, a stop with the words that the
app keeps running. Optional: successful deploys; **A deploy waits for approval**;
and, once for each, a [newer image](deploying.md#newer-images), a
[later version](deploying.md#later-versions) and **A pinned image is behind its
tag**. A destination you already had keeps its choices: tick the new kinds to get
them.

A message has names and fixed words, never output, variables or secrets, and
links to the page at the address you used when you saved the destination.

- One failure is told once until it changes or something succeeds. A deploy of
  other files or images that fails is another one.
- A waiting automatic deploy is told once for each stack and reason, until a
  deploy succeeds. A reason that passes by itself (stack or host busy, host
  away or not ready, a failed pull) is told only when it is still there ten
  minutes later.
- Alerts that come within 30 seconds are one message.
- A failed send is tried up to 8 times over about an hour, also across
  restarts. A refusal (most `4xx`; [for e-mail](#e-mail), `5xx`) is not tried again. The destination shows the
  last failure here and in Needs attention. It never affects a deploy.

A destination whose saved data cannot be read is skipped and shown here and in
Needs attention: delete it and add it again.

## Only about some stacks

A destination can be limited to stacks and [groups](groups.md), in its **About**
field. It is then told only of those stacks: nothing about hosts or
Brine's own backup. With nothing ticked it is told everything it chose. A removed
group or deleted stack stays ticked until you untick it, so the limit never
widens by itself. While the groups cannot be read, a destination limited to a
group is told of every stack.

## An app broke

A container of one of your stacks is unhealthy, restarting again and again, or
ended with an error, and has been for two minutes: one message names the stack's
broken services and what happened to each, such as `notes killed` or
`web and db crashed, cache unhealthy`. **Needs attention** judges a container by
the same rule and says the same word. A service whose containers differ gets one:
crashed, killed, restarting, unhealthy, then any other, in that order. The word is
the one when the alert is made: a service that goes from restarting to crashed is
not told again. Another service breaking is told too.

A container that is in none of Brine's stacks is never told. On the Dashboard and
in Needs attention it is listed under **Other containers**, and the count in the
header leaves it out. One that ended with an error leaves both pages a week after
it ended, or stays if that time is not known. **Containers** goes on showing it.

One more message says the stack is fine again, once those services run and
nothing of the stack has been wrong for five minutes. So an app that keeps
breaking is told once. One that you stop or remove instead is not called fine.

The same choice tells of an app that
[waits for its storage](reliability.md) too long, whose storage is gone while it
runs, or that is still unhealthy after Brine restarted it.

Not told: containers that you or Brine stopped
([how Brine knows](containers.md#stopped-crashed-or-killed)), jobs, a one-off
service that ended well, and anything while a request on the stack is open. A host
that cannot be read says neither broken nor fine, and the two minutes start again,
as they do when Brine starts.

It reads the samples Brine already takes: every 5 seconds on its own machine,
about once a minute on paired hosts. Alerts ask an engine nothing more. A host
with more than 1024 containers is not observed at all: no app there is told of as
broken or restarted, and **Needs attention** says so.

## Keys

Keys, mail passwords, and the Discord and Slack addresses, are never shown again. They are
encrypted in `<data-dir>/webhooks`, files 0600, with the encryption key beside
them. As with saved Git tokens, **a backup of Brine holds them**, so keep
backups private and revoke the keys if one leaks.
