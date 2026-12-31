---
title: Run in a Proxmox LXC
description: Settings that Docker, Podman and Brine need inside an unprivileged Proxmox container.
---

Run Brine, or a host's agent, inside an unprivileged LXC container. Tested on Proxmox VE 9.3 with Debian 13.

## Docker

1. In Proxmox, create the container with **Unprivileged container** and **Nesting** on.
2. Install Docker in it.
3. [Install Brine](/start/install/), or [add it as a host](/hosts/add/). Add `--cgroupns host` after `docker run -d` in the command.

Without step 3's option, CPU and memory stay **not reported**. **Load per core** is never reported in an LXC.

## Podman

As root, Podman needs only **Nesting** too. For rootless Podman:

1. On the Proxmox host, run this with your container's number for `101`:

   ```sh
   pct set 101 --dev0 /dev/net/tun,mode=0666
   pct reboot 101
   ```

2. In the container, set this line in both `/etc/subuid` and `/etc/subgid`, with your user's name:

   ```txt
   sam:10000:55536
   ```

3. As that user, run `podman system migrate`.

Images that use an ID above 55535, such as `nobody` (65534), do not work with that range.

## Folders and devices

ID 1000 in the container is 101000 on the Proxmox host. For an app that runs as user 1000:

```sh
chown -R 101000:101000 /srv/photos
pct set 101 --mp0 /srv/photos,mp=/mnt/photos
```

Then [mount](/recipes/data/) `/mnt/photos` in the recipe.

Pass in a device the same way, then name it in the recipe:

```sh
pct set 101 --dev1 /dev/dri/renderD128,mode=0666
```

With Docker or rootful Podman, leave out `containerPath`. A device keeps its path in an LXC.

<details>
<summary>If it does not work</summary>

| You see | Do |
|---|---|
| `fstype: overlay … permission denied` | Turn **Nesting** on and restart the container |
| `Failed to open() /dev/net/tun` | Pass in `/dev/net/tun`, as above |
| `newuidmap: write to uid_map failed` | Set the smaller range of IDs, as above |
| **The engine rejected ulimits** | Ask for no more than the container has: `ulimit -Hn`, `ulimit -Hl` |
| **The engine rejected sysctls** | Leave out `kernel.` and `fs.` settings, or use Docker. Podman cannot set them in an LXC |
| `bind mounts cannot have any filesystem-specific options` | Install `crun`. Podman uses Docker's `runc` |
| `unable to setup user: chown /dev/stdout` | Run the app as a user with an ID of 65535 or lower |

</details>
