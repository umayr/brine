---
title: Add a host
description: Connect another server to Brine with one command, without opening a port on it.
---

After this page, Brine manages a second machine. That machine runs an agent from
the Brine image, which connects out to Brine, so it needs no open port.

## Before you start

- Sign-in is on. Brine started with `--no-auth` cannot add hosts.
- The host has Docker 26 or newer, or Podman 4.9 or newer, and can pull the Brine
  image. If you built Brine yourself, set `--agent-image` to an image it can pull.
- The host can reach Brine's web port. Brine listens on `127.0.0.1` only, unless
  you [start it](/reference/flags/) with `--bind`, or put a proxy or tunnel in front.
- On Podman, run `systemctl enable --now podman.socket podman-restart.service`.
  For rootless Podman, see [Podman](/hosts/podman/#rootless).

## Add it

:::danger
**Deploy** access is close to root on that host: whoever controls Brine can run
any container there. Give it only to a host you want Brine to manage.
:::

1. Open **Hosts** and press **Add host**.
2. Type a **Name**: up to 64 letters, digits, dots, hyphens or underscores,
   starting with a letter or digit. `local` is taken by Brine's own host.
3. Choose the **Access**: **Read-only** shows containers, logs and metrics.
   **Deploy** also starts, stops, pulls and deploys. It can also offer
   **Allow consoles**, for a [shell in a container](/hosts/containers/#console).
4. Choose the **Engine**: **Docker**, **Podman** or **Podman, rootless**.
5. Check **Brine's address**. It must be the address as the host reaches it.
6. Press **Create command**, then **Copy command**.
7. Run it in a root shell on the host. For rootless Podman, run it
   [as your own user](/hosts/podman/#rootless) instead.

![Add host with the command to run](shot:add-host)

The dialog shows **Waiting for the host** until the agent connects. The command
works once, for 15 minutes, and not after Brine restarts. It contains a secret,
so do not save or share it. Do not just put `sudo` in front: the Podman command
has two parts.

The host keeps and enforces its access level. Brine cannot raise it.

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
| **Engine unavailable** after Docker restarts | Run `docker restart brine-agent` |

One engine takes one agent and one Brine. Two Brines on one engine are not
supported.

## Without a container

Run the released `brine` program on the host as `brine agent`, with the
`BRINE_JOIN=…` value from the command. See the
[agent flags](/reference/flags/). Upgrade such an agent yourself.

If you write your own service or Compose file, give it a stop timeout longer than
`--shutdown-wait` (3 minutes), or running deploys end as unknown. Mount the
agent's folder at the same path inside and outside the container.

## Next

[Choose the host's settings](/hosts/settings/), then set a new stack's host when
you make it.
