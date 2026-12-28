---
title: Security
description: Know what Brine can reach, open it safely to your network and protect its data folder.
---

Treat Brine's sign-in like a root login: access to the engine socket is root on
that machine, and **whoever signs in as the owner controls every host with Deploy
access**.

## Who reaches what

| Who | Reaches |
|---|---|
| Anyone | The sign-in page, the health check and static files |
| A signed-in person or their token | What their [role](/access/people/#roles) allows |
| The [API token](/access/tokens/#the-api-token) | Almost all the owner does, without a second factor |
| A limited or agent token | Only its own stacks and actions ([tokens](/access/tokens/)) |
| A webhook sender | One [trigger](/automation/webhooks/), with a valid signature |
| The metrics key | `GET /metrics` only |
| A host's agent | Its own connection, proven with its key |

## Open Brine to your network

As installed, only the server itself reaches Brine. Brine does not do HTTPS
itself. To reach it from elsewhere, do these in order:

1. [Change the password if others know it, and add a second factor](/access/sign-in/).
2. Put a reverse proxy or tunnel with HTTPS in front. It must keep the `Host` and
   `Origin` headers, allow WebSockets and not log `Sec-WebSocket-Protocol`.
3. Start Brine with `--secure-cookies`. After that, sign in over HTTPS.
4. Name the proxy with `--trusted-proxy 192.168.1.10`.

:::caution
Never sign in or send a token over plain HTTP from another machine: anyone on the
way can read it. If the proxy runs on another machine, keep its path to Brine on a
network you trust, or use a tunnel.
:::

With the proxy named, sign-in limits and the audit log see real addresses. Use the
address that Brine sees the proxy come from: in a container, that may be the
gateway of the engine's network. The [audit log](/access/audit/) shows it. Name
only proxies that set `X-Forwarded-For` themselves.

Never use `--no-auth`, except on your own machine for development. It turns off
sign-in, and Brine refuses it unless it listens on a loopback address. Never put a
proxy in front of it.

## Protect the data

The data folder holds keys, saved logins and password hashes. Brine refuses to
start unless:

- it is a real folder, not a symlink, owned by Brine's user with mode `0700`;
- no parent folder is writable by group or others (so not under `/tmp`);
- no access list (ACL) grants access.

Brine also refuses an NFS, SMB or FUSE folder when it cannot tell whether a file
has an ACL.

:::caution
[Backups of Brine](/backups/brine/) hold these secrets too, so encrypt them before
they leave the server. A restore brings back revoked tokens and disabled people.
:::

After a restore, regenerate the API token, revoke the metrics key, revoke old
[tokens](/access/tokens/) again and disable people again.

Keep passwords out of recipes and project files, and run only Git repositories you
trust.

## What a host learns

To plan or deploy, Brine sends the host the stack's variables and **all** shared
variables, also those the recipe does not read. Keep a value that not every host
may see on the stack itself, or make it a [secret](/stacks/secrets/).

A read-only host never sends environment values, though it sends container logs as
they are. A deploy host does send values when an owner brings a running app in.

A host's agent that [upgrades itself](/hosts/settings/#upgrades) takes a newer
release from the repository its own image came from. Whoever can publish there
decides what runs, so consider leaving this off on a read-only host.

## Lost access

| Lost | Do |
|---|---|
| Owner password or second factor | [Reset it on the server](/access/sign-in/#lost-the-password) |
| API token | **Settings → General → Regenerate** |
| Metrics key | Create a new one; it is never shown again |
| A webhook secret | **Rotate secret** on the trigger or endpoint |
| A Git or registry login | Save a new one in **Settings**, and revoke the old one at its server |
| The `hosts` folder in the data folder | Restore it, or remove and add every host again |
