---
title: Connect containers
description: The stack network, your own and shared networks, addresses at home, and one service using another's network.
---

Let containers reach each other, other stacks and your home network.

Without any network settings, all services of a stack share one network named after the
stack. They reach each other by service name, such as `db`.

## Declare networks

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
networks {
  ["backend"] { internal = true }
  ["proxy"] { ownership = "external"; engineName = "proxy" }
}
services {
  ["web"] {
    image = "ghcr.io/example/photos:2.4"
    networks {
      ["default"] {}
      ["proxy"] { aliases { "photos" } }
    }
  }
}
```

| Setting | What it does |
|---|---|
| `["backend"] {}` | Brine creates `photos_backend` |
| `ownership = "external"` | The network must exist. Brine never changes or removes it |
| `internal = true` | No way out to the internet |
| `["default"] {}` on a service | Keeps the stack network too |
| `aliases` | Extra names. On an external network, only these names work |

A service with `networks` joins only the ones it lists. More than one needs Docker, or
Podman 5 or newer. A change to a service's networks replaces its container.

Brine refuses the plan if a network it made earlier now differs in settings. It also
refuses a stack named `bridge`, `default`, `host` or `none`.

## Use the host's network, or none

Write `network = "host"` or `network = "none"` in place of `networks`. Neither goes
with `ports`.

## Give a container its own address at home

A `macvlan` network puts a container on your home network with its own address:

```pkl
networks {
  ["lan"] {
    driver = "macvlan"
    parent = "eth0"
    ipv4 {
      subnet = "192.168.1.0/24"
      gateway = "192.168.1.1"
      ipRange = "192.168.1.224/27"
    }
  }
}
services {
  ["dns"] {
    image = "ghcr.io/example/dns:1.4"
    networks { ["lan"] { ipv4Address = "192.168.1.53" } }
  }
}
```

`parent` is the host's network interface. `ipvlan` is the same, but containers share the
host's MAC address.

:::caution
Nothing can tell whether another machine already uses an address. Keep fixed addresses
and `ipRange` out of your router's DHCP pool.
:::

- Connect to the container's own address. A published port is refused if the service has
  no other network.
- The host itself cannot reach that address. To reach the container from the host, add
  `["default"] {}` and publish a port.
- It needs a rootful engine. Podman must be 5 or newer, and names do not resolve there.
- Put fixed addresses outside `ipRange`, or the engine may hand one out first.
- To use the network in another stack too, declare it there as `external`.

## Share another service's network

```pkl
services {
  ["vpn"] {
    image = "ghcr.io/example/vpn:3"
    ports { ["web"] { target = 8080; published = 8080 } }
  }
  ["downloader"] {
    image = "ghcr.io/example/downloader:5"
    network { service = "vpn" }
  }
}
```

Publish the ports on `vpn`. The other service cannot have its own ports or networks,
and neither of the two can be privileged or have hooks. Replacing `vpn` replaces both.

If `vpn` restarts by itself, the other service loses its network.
[Brine puts that right](/stacks/keep-running/); with Dill alone, run
`dill restart downloader`.

## When Docker has no addresses left

Docker makes about 30 networks and then refuses. Brine then takes a free range from
`10.213.0.0/16`, and the deploy says which one. If your home network or VPN uses that
block, set another with [`--network-range`](/reference/flags/).
