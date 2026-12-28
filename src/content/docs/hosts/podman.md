---
title: Use Podman
description: Add a rootful or rootless Podman host, and see what differs from Docker.
---

Run your stacks on Podman 4.9 or newer, mostly as on Docker.

## Set up a Podman host

1. Run this on the host. The second service starts your containers after a reboot.

   ```sh
   systemctl enable --now podman.socket podman-restart.service
   ```

2. [Add the host](/hosts/add/) with the engine **Podman**.
3. Set `engine = "podman"` in the recipes that run there.

## Set up rootless

Rootless runs stacks as an ordinary user. Rootless Docker is not offered.

:::caution
Rootless Podman cannot deliver [secret files](/stacks/secrets/). A stack that grants a secret cannot be planned, deployed, started or restarted there.
:::

1. Log in as the user whose Podman runs the stacks.
2. Run:

   ```sh
   systemctl --user enable --now podman.socket podman-restart.service
   loginctl enable-linger "$USER"
   ```

3. [Add the host](/hosts/add/) with the engine **Podman, rootless**.
4. Run its command **without `sudo`**, in that same login shell.

Rootless cannot publish ports below 1024 unless the host allows it. [Off-site backups](/backups/offsite/) need a rootful engine.

## What differs

| Topic | On Podman |
|---|---|
| `restart = "unless-stopped"` | Older releases, such as 5.4, do not start the app after a reboot. **Plan** warns; use `"always"` |
| **Stopped** and **Killed** | Podman 5 forgets at a reboot who stopped a container, so it can show **Killed**. A container that did not come back can show **Stopped** |
| [Storage marker](/stacks/keep-running/) on a volume | Before Podman 5.4, the app can start before its storage is there |
| Log files | One file is kept |
| Memory figures | File cache is not counted, unlike Docker |
| Container usage | Missing where the engine reports none, such as without cgroups |
| Disk usage | No build cache figure. A build can leave unnamed images behind |
| Saved Docker Hub login | Used only for images written with `docker.io/` |
| Bringing a running app in | GPUs are not reported, and rootless Podman reports no devices. Add `gpus` or `devices` yourself |

Read [what a change of engine loses](/hosts/settings/#change-access-or-engine) before you switch a host.

<details>
<summary>A stack needs a secret on rootless, or the agent stops</summary>

A [variable](/stacks/variables/) can replace a secret, but anyone who can inspect the container can read it. Engines with user-namespace remapping refuse secret files too.

The agent keeps its folder in `~/brine-agent`. Without lingering it stops when you log out.

</details>
