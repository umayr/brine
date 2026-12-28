---
title: Podman
description: What works differently on Podman, and how to add a rootless Podman host.
---

Brine works with Podman 4.9 or newer, mostly as it does with Docker. Here is what
differs.

## Set up a Podman host

```sh
systemctl enable --now podman.socket podman-restart.service
```

The second service starts your containers after a reboot. Then
[add the host](/hosts/add/) with the engine **Podman**, and set `engine = "podman"`
in the recipes that run there.

## Rootless

Choose **Podman, rootless** to run stacks as an ordinary user. Rootless Docker is
not offered.

:::caution
Rootless Podman cannot deliver [secret files](/stacks/secrets/): plan, deploy,
start and restart are refused for a stack that grants a secret. Do not choose it
for such a stack.
:::

1. Log in as the user whose Podman runs the stacks.
2. Run:

   ```sh
   systemctl --user enable --now podman.socket podman-restart.service
   loginctl enable-linger "$USER"
   ```

3. Add the host and run its command **without `sudo`**, in that same login shell.

The agent keeps its folder in `~/brine-agent`. Without lingering it stops when you
log out.

Rootless Podman also cannot publish ports below 1024 unless the host allows it.
The [off-site backup blocks](/backups/offsite/) need a rootful engine.

A [variable](/stacks/variables/) can replace a secret, but anyone who can inspect
the container can read it. Engines with user-namespace remapping refuse secret
files too.

## Differences

| Topic | On Podman |
|---|---|
| `restart = "unless-stopped"` | Older releases, such as 5.4, do not start the app after a reboot. **Plan** warns; use `"always"` |
| **Stopped** and **Killed** | Podman 5 forgets at a reboot who stopped a container, so it can show **Killed**. A container that did not come back after a reboot can show **Stopped** |
| [Storage marker](/stacks/keep-running/) on a volume | Before Podman 5.4, the app can start before its storage is there |
| Log files | One file is kept |
| Memory figures | File cache is not counted, unlike Docker |
| Container usage | Missing where the engine reports none, such as without cgroups |
| Disk usage | No build cache figure. A build can leave unnamed images behind |
| Saved Docker Hub login | Used only for images written with `docker.io/` |
| Bringing a running app in | GPUs are not reported, and rootless Podman reports no devices. Add `gpus` or `devices` yourself |

To switch a host between Docker and Podman, or between rootful and rootless, see
[changing the engine](/hosts/settings/#access-console-and-engine) first.
