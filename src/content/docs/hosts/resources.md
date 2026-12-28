---
title: Networks and volumes
description: Make a network that several stacks share, and see which volumes are in use.
---

**Resources** has tabs for **Images**, **Networks** and **Volumes** on every host.
Here you make networks that several stacks share, such as one for a reverse proxy.

![The Resources page: networks and volumes](shot:resources)

## Make a shared network

1. Open **Resources → Networks** and press **New network**.
2. Choose the **Host** and type a **Name**.
3. If you need them, open **More**: **Subnet**, **Gateway**, **Internal** (no way
   out of the host) and **IPv6**.
4. Press **Create network**.

It is a bridge network, and containers on it find each other by name. Anyone who
[may deploy](/access/people/) can make one.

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

If **Plan** finds the network missing, press **Create network** there. It opens
the same dialog and plans again. Nothing creates a network by itself.

## Addresses

Leave **Subnet** empty and Brine takes a free one. To choose where from, set
**Settings → General → Addresses for new networks**, for example `10.200.0.0/16`,
and press **Save range**. Each new network then gets a free /24 of it.

| You see | Do |
|---|---|
| The subnet overlaps a network or route | Choose another; the message names the clash |
| No free /24 in the range | Set a larger range, or give a subnet |

Brine does not see routes that a VPN keeps in its own table, as Tailscale does.
Choose a subnet that you know is free.

## Remove a network

An owner can remove a network when no container is attached and no stack on that
host names it. For a network that Brine did not make, type its name. The engine's
own networks and a stack's networks are not offered.

Brine knows which stacks name a network from their plans and deploys. A stack you
never planned on the host does not protect it.

## Volumes

Brine only shows volumes. A volume used by any container, running or stopped, is
in use. **Probably unused** is a hint, and **use unknown** means Brine could not
read everything. There is no prune, so nothing here deletes your data.

A stack's files and data are on [its own page](/stacks/data/).
