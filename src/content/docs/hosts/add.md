---
title: Add a host
description: Connect another server to Brine with one command, without opening a port on it.
---

Manage a second server too, with one command and no open port on it.

## Before you start

- Keep sign-in on. Brine started with `--no-auth` cannot add hosts.
- Install Docker 26 or newer, or Podman 4.9 or newer, on the host.
- Let the host reach Brine's web port, which listens on `127.0.0.1` only. Use a [proxy or tunnel](/access/security/#open-brine-to-your-network), or [`--bind`](/reference/flags/).
- On Podman, run `systemctl enable --now podman.socket podman-restart.service` on the host.

## Add the host

:::danger
**Deploy** access is close to root on that host. Whoever controls Brine can run any container there.
:::

1. Open **Hosts** and press **Add host**.
2. Type a **Name**.
3. Choose the **Access** and the **Engine**.
4. Check that **Brine's address** is the one the host reaches.
5. Press **Create command**, then **Copy command**.
6. Run it in a root shell on the host. For rootless Podman, [run it as your user](/hosts/podman/#set-up-rootless).

| Access | Brine can | Extra choice |
|---|---|---|
| **Read-only** | Show containers, logs and metrics | **Upgrade by itself**, for the [agent](/hosts/settings/#upgrade-agents) |
| **Deploy** | Also start, stop, pull and deploy | **Allow consoles**, for a [shell](/hosts/containers/#open-a-console) |

The host enforces its access, and Brine cannot raise it.

![Add host with the command to run](shot:add-host)

The dialog shows **Waiting for the host** until it connects. The command holds a secret, so do not save or share it. It works once, for 15 minutes, and not after Brine restarts.

Next, [set limits for its apps](/hosts/settings/#set-limits-for-apps), then choose it for a new stack.

## If it does not connect

| You see | Do |
|---|---|
| The host never connects | Open Brine's address from the host, for example with `curl` |
| **refused** beside the host | Open the host to see why, often an [old agent](/hosts/settings/#upgrade-agents) |
| The agent is on Brine's own engine | Remove it. Brine already manages that engine |
| **Engine unavailable** after Docker restarts | Run `docker restart brine-agent` on the host |

<details>
<summary>A name or the command is refused</summary>

A name has up to 64 letters, digits, dots, hyphens or underscores. It starts with a letter or digit. `local` means Brine's own host.

On Podman, do not just put `sudo` in front: the command has two parts. Each engine takes one agent and one Brine.

</details>

<details>
<summary>Brine is behind a proxy</summary>

The agent and Brine encrypt their connection themselves, so a self-signed certificate works. The proxy must:

- pass WebSocket upgrades for `/agent/connect`, without its own login;
- keep idle connections open for more than 20 seconds;
- limit the request rate per address itself, if it faces the internet.

</details>

<details>
<summary>You built Brine yourself</summary>

The host must be able to pull the Brine image. Set `--agent-image` to an image that it can pull.

</details>

<details>
<summary>Run the agent without a container, or in your own Compose file</summary>

Run the released `brine` program on the host. Take the `BRINE_JOIN=…` value and the flags after `agent` from the command. Run `brine agent` with both, see the [agent flags](/reference/flags/), and upgrade it yourself.

In your own service or Compose file, give it a stop timeout above `--shutdown-wait` (3 minutes). Otherwise running deploys end as unknown. In a container, mount the agent's folder at the same path inside and outside.

</details>
