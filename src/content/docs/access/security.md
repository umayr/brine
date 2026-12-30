---
title: Secure Brine
description: Open Brine safely to your network and protect its data folder.
---

Open Brine to your network safely, and protect its data.

Treat its sign-in like root: the owner controls every host with **Deploy** access.

## Open Brine to your network

As installed, only the server itself reaches Brine. Brine does not do HTTPS itself.

:::caution
Never sign in or send a token over plain HTTP from another machine. Anyone on the way can read it.
:::

1. [Change a password that others know, and add a second factor](/access/sign-in/).
2. Put a reverse proxy or tunnel with HTTPS in front, for example [Caddy](/access/https/). It must keep `Host` and `Origin`, allow WebSockets and not log `Sec-WebSocket-Protocol`.
3. Start Brine with `--secure-cookies`, then sign in over HTTPS.
4. Name the proxy with `--trusted-proxy 192.168.1.10`. Name only one that sets `X-Forwarded-For` itself.

If the proxy is on another machine, use a tunnel or a network you trust between them.

Over plain HTTP, sign-in answers `403` unless the proxy passes the `Host` header. A [trusted proxy](/reference/flags/) may send `X-Forwarded-Host` instead.

:::danger
Never put a proxy in front of `--no-auth`, which turns off sign-in. Use it only on a loopback address, on your own machine, for development.
:::

## Protect the data

The data folder holds keys, saved logins and password hashes. Encrypt [backups of Brine](/backups/brine/) before they leave the server, as they hold them too.

A restore brings back revoked tokens and disabled people. After it, regenerate the API token, revoke the metrics key, revoke old [tokens](/access/tokens/) again and disable people again.

Keep passwords out of recipes and project files. Run only Git repositories you trust.

## What a host learns

Plan and deploy send a host the stack's variables and **all** shared variables. Keep a value that not every host may see on the stack, or make it a [secret](/stacks/secrets/).

An agent that [upgrades itself](/hosts/settings/#upgrade-agents) runs what its image's repository publishes. Consider leaving **Upgrade by itself** off on a read-only host.

<details>
<summary>Who can reach what</summary>

| Who | Reaches |
|---|---|
| Anyone | The sign-in page, the health check and static files |
| A signed-in person or their token | What their [role](/access/people/#roles) allows |
| The [API token](/access/tokens/#the-api-token) | Almost all the owner does, without a second factor |
| A limited or agent token | Only its own stacks and actions ([tokens](/access/tokens/)) |
| A webhook sender | One [trigger](/automation/webhooks/), with a valid signature |
| The metrics key | `GET /metrics` only |
| A host's agent | Its own connection, proven with its key |

</details>

<details>
<summary>You lost a password, token or key</summary>

| Lost | Do |
|---|---|
| Owner password or second factor | [Reset it on the server](/access/sign-in/#lost-the-password) |
| API token | **Settings → General → Regenerate** |
| Metrics key | Create a new one; it is never shown again |
| A webhook secret | **Rotate secret** on the trigger or endpoint |
| A Git or registry login | Save a new one in **Settings**, and revoke the old one at its server |
| The `hosts` folder in the data folder | Restore it, or remove and add every host again |

</details>

<details>
<summary>Brine refuses its data folder, or the proxy's address is wrong</summary>

The data folder must be a real folder, not a symlink, owned by Brine's user with mode `0700`. No parent folder may be writable by group or others, so not under `/tmp`. No access list (ACL) may grant access. Brine also refuses an NFS, SMB or FUSE folder when it cannot tell whether a file has an ACL.

For `--trusted-proxy`, give the address that Brine sees the proxy come from. In a container, that may be the gateway of the engine's network. The [audit log](/access/audit/) shows it.

</details>

<details>
<summary>What a read-only host receives</summary>

A read-only host is never sent environment values, though it sends container logs as they are. A deploy host does send values when an owner brings a running app in.

</details>
