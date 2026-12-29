---
title: Connect containers
description: Connect stacks, give a container its own address at home, or send traffic through another service.
---

Let containers reach each other, other stacks and your home network.

Services of one stack already reach each other by name, such as `db`. Write no network settings for that.

## Connect to another stack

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
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1:3000/ || exit 1" }
    networks {
      ["default"] {}
      ["proxy"] { aliases { "photos" } }
    }
  }
}
```

| You write | What it does |
|---|---|
| `ownership = "external"` | Uses a network that must exist. Brine never changes or removes it |
| `aliases` | Adds names. On an external network, only these names work |
| `["default"] {}` on a service | Keeps the stack network too |
| `["backend"] {}` | Brine creates `photos_backend` |
| `internal = true` | No way out to the internet |

A service with `networks` joins only the ones it lists. Changing them replaces its container.

## Give a container its own address at home

A `macvlan` network puts a container on your home network.

:::caution
Nothing can tell whether another machine already uses an address. Keep fixed addresses and `ipRange` out of your router's DHCP pool.
:::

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

1. Set `parent` to the host's network interface.
2. Put fixed addresses outside `ipRange`, or the engine may hand one out first.
3. Connect to the container's own address.

The host itself cannot reach that address. For that, add `["default"] {}` and publish a port.

## Send traffic through another service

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

Publish the ports on `vpn`. `downloader` cannot have its own ports or networks. Neither service can be privileged or have hooks.

Replacing `vpn` replaces both. If `vpn` restarts by itself, `downloader` loses its network. [Brine puts that right](/stacks/keep-running/); with Dill alone, run `dill restart downloader`.

## Use the host's network, or none

Write `network = "host"` or `network = "none"` in place of `networks`. Neither goes with `ports`.

<details>
<summary>What macvlan needs, and ipvlan</summary>

It needs a rootful engine. Podman must be 5 or newer, and names do not resolve there.

A published port is refused if the service has no other network. To use the network in another stack, declare it there as `external`.

`ipvlan` is the same, but containers share the host's MAC address.

</details>

<details>
<summary>When a plan is refused</summary>

- More than one network for a service or job needs Docker, or Podman 5 or newer.
- A network that Brine made earlier must not differ in settings.
- A stack cannot be named `bridge`, `default`, `host` or `none`.

</details>

<details>
<summary>When Docker has no addresses left</summary>

Docker makes about 30 networks and then refuses. Brine then takes a free range from `10.213.0.0/16`, and the deploy says which one. If your home network or VPN uses that block, set another with [`--network-range`](/reference/flags/).

</details>
