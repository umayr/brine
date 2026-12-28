---
title: Podman
description: What works differently on Podman, and how to add a rootless Podman host.
---

Brine works with Podman 4.9 or newer. Most things are as on Docker. This page
lists what is not.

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

1. Log in as the user whose Podman runs the stacks.
2. Run:

   ```sh
   systemctl --user enable --now podman.socket podman-restart.service
   loginctl enable-linger "$USER"
   ```

3. Add the host and run its command **without `sudo`**, in that same login shell.

The agent keeps its folder in `~/brine-agent`. Without lingering it stops when you
log out.

:::caution
Rootless Podman cannot deliver [secret files](/stacks/secrets/). Plan, deploy,
start and restart are refused for a stack that grants a secret.
:::

Use a rootful engine for such a stack. A [variable](/stacks/variables/) works too,
but anyone who can inspect the container can read it.

The same applies to engines with user-namespace remapping.

## Differences

| Topic | On Podman |
|---|---|
| `restart = "unless-stopped"` | Older releases, such as 5.4, do not start the app after a reboot. **Plan** warns; use `"always"` |
| Stopped or killed | Podman 5 forgets at a reboot who stopped a container, so it can show **Killed**. After a reboot, one that did not come back can show **Stopped** |
| Storage marker on a volume | Before Podman 5.4, the app is not held until storage is there |
| Log files | One file is kept |
| Memory figures | File cache is not counted, unlike Docker |
| Container usage | Missing where the engine reports none, such as without cgroups |
| Disk usage | No build cache figure. A build can leave unnamed images behind |
| Saved registry login | Used only for images written with `docker.io/` |
| Rootless GPUs and devices | Not reported when you bring a running app in. Add `gpus` or `devices` yourself |

## Switch a host between engines

See [changing the engine](/hosts/settings/#access-console-and-engine). Stop the
old agent first, with the command the dialog shows.
