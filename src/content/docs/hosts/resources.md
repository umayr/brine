---
title: Images, networks and volumes
description: Free disk space, make a network that several stacks share, and see which volumes are in use.
---

Free disk space, and let several stacks share a network.

![The Resources page: networks and volumes](shot:resources)

## Free disk space

:::danger
Do not run `docker system prune`, `container prune` or `volume prune` (or Podman's) on a host Brine deploys to. They can delete your apps' data, and images that rolling back needs.
:::

As an owner:

1. Open **Resources → Images** and press **Disk usage**.
2. Check the ticked images. Ones that no stack here ran are not ticked.
3. Press **Remove**.

Brine keeps the images that rolling back or restoring data needs. If nothing can be removed, the page says why. Often a stack needs one **Plan** first.

## Make a shared network

1. Open **Resources → Networks** and press **New network**.
2. Choose the **Host**, if you have several, and type a **Name**.
3. Press **Create network**.
4. Name it in each stack that joins:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
networks { ["proxy"] { ownership = "external" } }
services {
  ["web"] {
    image = "nginx:1.29"
    healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
    networks { ["proxy"] {} }
  }
}
```

Containers on it find each other by name. If **Plan** finds the network missing, press **Create network** there.

## Remove a network

An owner can remove one that no container uses and no stack on that host names. A stack that you never planned there does not protect it.

## Check volumes

Brine only shows volumes, so nothing on the **Volumes** tab deletes data. **probably unused** is a hint, not proof. A stack's files and data are on [its own page](/stacks/data/).

<details>
<summary>Pull or delete one image</summary>

An owner presses **Pull** to fetch an image. For a private registry, open **Private registry** there; that login is used once and not saved. **Remove** on an image's line deletes one that no container uses.

</details>

<details>
<summary>Choose subnets and addresses</summary>

In the new network dialog, **More** has **Subnet**, **Gateway**, **Internal** (no way out of the host) and **IPv6**.

With **Subnet** empty, the engine picks. To choose the range, set **Settings → General → Addresses for new networks**, such as `10.200.0.0/16`, and press **Save range**. Each new network then gets a free /24 of it.

| You see | Do |
|---|---|
| `subnet … overlaps …` | Choose another subnet; the message names the clash |
| `no subnet of … is free` | Set a larger range, or give a subnet |

Brine does not see routes that a VPN keeps in its own table, as Tailscale does. Choose a subnet that you know is free.

</details>

<details>
<summary>A network or volume cannot be removed, or its use is unknown</summary>

Anyone who [may deploy](/access/people/) can make a network. To remove one that Brine did not make, type its name. The engine's own networks and a stack's own networks cannot be removed here. Brine knows which stacks name a network from their plans and deploys.

A volume of any container, running or stopped, is in use. **use unknown** means Brine could not read everything.

</details>
