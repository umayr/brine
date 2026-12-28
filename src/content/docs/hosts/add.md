---
title: Add a host
description: Connect another server to Brine with one command, without opening a port on it.
---

With one command, Brine manages a second machine too. That machine runs an agent
from the Brine image. The agent connects out to Brine, so the machine needs no
open port.

## Before you start

- Sign-in is on. Brine started with `--no-auth` cannot add hosts.
- The host has Docker 26 or newer, or Podman 4.9 or newer, and can pull the Brine
  image. If you built Brine yourself, set `--agent-image` to an image it can pull.
- The host can reach Brine's web port. Brine listens on `127.0.0.1` only, so
  [put a proxy or tunnel in front](/access/security/#open-brine-to-your-network),
  or [start Brine with `--bind`](/reference/flags/).
- On Podman, run `systemctl enable --now podman.socket podman-restart.service` on
  the host. For rootless Podman, see [Podman](/hosts/podman/#rootless).

## Add it

:::danger
**Deploy** access is close to root on that host: whoever controls Brine can run
any container there. Give it only to a host you want Brine to manage.
:::

1. Open **Hosts** and press **Add host**.
2. Type a **Name**: up to 64 letters, digits, dots, hyphens or underscores,
   starting with a letter or digit. `local` means Brine's own host, so do not use
   it.
3. Choose the **Access**, as in the table below.
4. Choose the **Engine**: **Docker**, **Podman** or **Podman, rootless**.
5. Check **Brine's address**. It must be the address as the host reaches it.
6. Press **Create command**, then **Copy command**.
7. Run it in a root shell on the host. For rootless Podman, run it
   [as your own user](/hosts/podman/#rootless) instead.

| Access | Brine can | Extra choice |
|---|---|---|
| **Read-only** | Show containers, logs and metrics | **Upgrade by itself** lets Brine [upgrade the agent](/hosts/settings/#upgrades) |
| **Deploy** | Also start, stop, pull and deploy | **Allow consoles** lets you open a [shell in a container](/hosts/containers/#console) |

The host keeps and enforces its access level. Brine cannot raise it.

![Add host with the command to run](shot:add-host)

The dialog shows **Waiting for the host** until the agent connects. The command
works once, for 15 minutes, and not after Brine restarts.

The command contains a secret, so do not save or share it. Do not just put `sudo`
in front: the Podman command has two parts.

## Behind a proxy

The agent and Brine encrypt their connection themselves, so a self-signed
certificate works. The proxy must:

- pass WebSocket upgrades for `/agent/connect`, without its own login;
- keep idle connections open for more than 20 seconds;
- limit the request rate per address itself, if it faces the internet.

## If it does not work

| You see | Do |
|---|---|
| The host never connects | Open Brine's address from the host, for example with `curl` |
| **refused** beside the host | Open the host: the page says why, often a [version mismatch](/hosts/settings/#upgrades) |
| The agent is on the engine Brine itself uses | Remove it. Brine already manages that engine |
| **Engine unavailable** after Docker restarts | Run `docker restart brine-agent` on the host |

Each engine takes one agent and one Brine. Two Brines on one engine do not work.

## Without a container

You can run the released `brine` program on the host instead. From the command
that Brine gives, take the `BRINE_JOIN=…` value and the flags after `agent`, and
run `brine agent` with both. See the [agent flags](/reference/flags/). Upgrade
such an agent yourself.

In your own service or Compose file, give the agent a stop timeout longer than
`--shutdown-wait` (3 minutes), or running deploys end as unknown. In a container,
mount the agent's folder at the same path inside and outside.

## Next

[Choose the host's settings](/hosts/settings/). Then choose this host when you
make a new stack.
