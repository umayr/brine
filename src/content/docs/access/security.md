---
title: Security
description: Know what Brine can reach, protect its data folder and open it safely to your network.
---

Brine controls containers, so treat it like a root login. This page says who
reaches what and how to keep it closed.

:::danger
Access to the engine socket is root on that machine. **Whoever signs in as the
owner controls every host with Deploy access.**
:::

## Who reaches what

| Who | Reaches |
|---|---|
| Anyone | The sign-in page, the health check and static files |
| A signed-in person or their token | What their [role](/access/people/#roles) allows |
| A limited or agent token | Only its own stacks and actions ([tokens](/access/tokens/)) |
| A webhook sender | One [trigger](/automation/webhooks/), with a valid signature |
| The metrics key | `GET /metrics` only |
| A host's agent | Its own connection, proven with its key |

## Open Brine to your network

Brine listens on `127.0.0.1` only. It does not do HTTPS itself. To reach it from
elsewhere:

1. Put a reverse proxy or tunnel with HTTPS in front.
2. Start Brine with `--secure-cookies`, or an `https` `--public-url`.
3. Name the proxy with `--trusted-proxy 192.168.1.10`, so limits and the audit log
   see real addresses. Name only proxies that set `X-Forwarded-For` themselves.
4. Add a [second factor](/access/sign-in/#add-a-second-factor).

Never use `--no-auth` except on your own machine for development. It turns off
sign-in. Never put a proxy in front of it.

## What a host learns

To plan or deploy, Brine sends the host the stack's variables and **all** shared
variables, also those the recipe does not read. Keep a value that not every host
may see on the stack itself, or make it a [secret](/stacks/secrets/).

A read-only host never sends environment values, though container logs are sent as
they are. A deploy host does send them when an owner brings a running app in.

An agent's self-upgrade takes a newer release from the repository its own image
came from. Whoever can publish there decides what runs, so consider leaving it off
on a read-only host.

## Protect the data

The data folder holds keys, saved logins and password hashes. Brine refuses to
start unless:

- it is a real folder, not a symlink, owned by Brine's user with mode `0700`;
- no parent folder is writable by group or others (so not under `/tmp`);
- no access list (ACL) grants access.

NFS, SMB and FUSE folders are refused when they cannot say whether a file has an
ACL. One Brine uses a folder at a time.

**Backups of Brine hold these secrets too.** Encrypt them before they leave the
server. After a restore, regenerate the API token, revoke the metrics key and
revoke old [tokens](/access/tokens/) again.

Do not put passwords in recipes, project files or logs. Run only Git repositories
you trust.

## Lost access

| Lost | Do |
|---|---|
| Owner password or second factor | [Reset it on the server](/access/sign-in/#lost-the-password) |
| API token | **Settings → General → Regenerate** |
| Metrics key | Create a new one; it is never shown again |
| A webhook secret | **Rotate secret** on the trigger or endpoint |
| A Git or registry login | Save a new one in **Settings**, revoke the old at its server |
| The `hosts` folder in the data folder | Restore it, or remove and add every host again |
