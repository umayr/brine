---
title: Images, networks and volumes
description: Free disk space, make a network that several stacks share, and see which volumes are in use.
---

Under **Resources**, the tabs **Images**, **Networks** and **Volumes** show what
each host keeps besides its containers.

![The Resources page: networks and volumes](shot:resources)

## Images and disk space

On **Images**, an owner can fetch an image with **Pull**, and delete one that no
container uses with **Remove** on its line. For a private registry, open
**Private registry** in the dialog. That login is used once and not saved.

**Disk usage** shows what fills a host's disk. An owner can remove several unused
images there. Images that no stack here ran are not ticked. Brine keeps the images
that rolling back or restoring data needs, and says why.

If nothing can be removed, the page says why. Often a stack needs one **Plan**
first.

:::danger
Do not run `docker system prune`, `container prune` or `volume prune` (or the
Podman forms) on a host Brine deploys to. They can delete your apps' data, and
images that rolling back needs.
:::

## Make a shared network

A shared network joins several stacks, such as your apps and a reverse proxy.
Anyone who [may deploy](/access/people/) can make one.

1. Open **Resources → Networks** and press **New network**.
2. Choose the **Host**, if you have several, and type a **Name**.
3. If you need them, open **More**: **Subnet**, **Gateway**, **Internal** (no way
   out of the host) and **IPv6**.
4. Press **Create network**.

Then name it in each stack that joins:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
networks { ["proxy"] { ownership = "external" } }
services {
  ["web"] {
    image = "nginx:1.29"
    networks { ["proxy"] {} }
  }
}
```

Containers on it find each other by name. If **Plan** finds the network missing,
press **Create network** there. It opens the same dialog and plans again.

### Addresses

With **Subnet** empty, the engine picks the addresses. To choose where they come
from, set **Settings → General → Addresses for new networks**, for example
`10.200.0.0/16`, and press **Save range**. Each new network then gets a free /24
of it.

| You see | Do |
|---|---|
| `subnet … overlaps …` | Choose another subnet; the message names the clash |
| `no subnet of … is free` | Set a larger range, or give a subnet |

Brine does not see routes that a VPN keeps in its own table, as Tailscale does.
Choose a subnet that you know is free.

## Remove a network

An owner can remove a network when no container is attached and no stack on that
host names it. For a network that Brine did not make, type its name. The engine's
own networks and a stack's own networks cannot be removed here.

Brine knows which stacks name a network from their plans and deploys. A stack you
never planned on the host does not protect it.

## Volumes

Brine only shows volumes, so nothing on this tab deletes data. A volume of any
container, running or stopped, is in use. **probably unused** is a hint, not proof,
and **use unknown** means Brine could not read everything.

A stack's files and data are on [its own page](/stacks/data/).
