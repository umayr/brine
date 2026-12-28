# Networks

With no `networks`, every service joins one bridge network named after the stack and resolves the others by service name. To use several, or one that already exists, declare them:

```pkl
networks {
  ["backend"] {}                                            // <stack>_backend, created by Dill
  ["edge"] { ownership = "external"; engineName = "proxy" } // must exist
  ["db"] { internal = true }                                // no outside connectivity
}
services {
  ["api"] {
    image = "example.com/api:1"
    networks {
      ["backend"] { aliases { "api-internal" } }
      ["edge"] { aliases { "api" } }
      ["default"] {}                           // also the stack network
    }
  }
}
```

Properties: [recipe reference](recipe.md#network). Example: [`examples/networks`](../examples/networks/compose.pkl).

## Rules

- **Managed** networks are created just before first use, and labelled. An existing one is reused only if the labels, `driver`, `internal`, `parent`, `mode`, `ipv4` and `ipv6` match; otherwise `plan` says what differs and refuses. Dill never recreates or relabels it.
- The **stack network** must be the stack's own. `plan` and `up` refuse a new stack when a network of its name exists without the stack's labels, or when the name is `bridge`, `default`, `host` or `none`, which the engines use themselves. A stack that has containers goes on with the network it is on. It is made only when a service, a job or a snapshot command joins it; one that nothing uses any more stays until `teardown`.
- **External** networks are only inspected. A missing one fails `plan` and `up` before anything is created.
- Managed networks resolve service names and aliases; external ones only the aliases you list. Container names always resolve.
- Changing attachments, aliases, `engineName` or `internal` recreates the attached services. `plan` shows it per network. A container attached to another network by hand is recreated.
- More than one attachment on a service needs Docker or Podman 5+. Podman 4 is refused at `plan` and `up`.
- `down` and `rm` keep networks. `teardown` removes the stack's managed ones when nothing is attached, never external ones.
- Not supported: driver options, declaring `bridge`, `host` or `none`.

A service may set `network` in place of `networks`: `"bridge"`, `"host"` or `"none"` of the engine. `"host"` and `"none"` cannot be combined with `ports`.

## When the engine has no address range left

Docker gives out about 30 networks from its own pools, and then refuses to make another. Only then does Dill pick the range itself: the first free `/26` of `10.213.0.0/16` that no network of the engine overlaps, with the first address as gateway. The deploy says which it picked.

- Set another block with `--network-range`: private IPv4, `/8` to `/24`. `brine`, `brine agent` and `dill` each take it. Brine's [New network](../../docs/containers.md#shared-networks) uses it too, where **Settings → General** has no range.
- It applies to the stack network and to managed bridge networks without `ipv4`. External, `macvlan` and `ipvlan` networks and a subnet of your own are left as they are.
- The range is not part of the recipe: `plan` does not predict it, and reuses the network afterwards.
- Docker does not check it against the host's routes. If your network uses addresses in the block, set another.
- When the block is full, remove unused networks or set another block.

## Give a container its own address at home

A `macvlan` network puts containers on the network of a host interface, each with its own address:

```pkl
networks {
  ["lan"] {
    driver = "macvlan"
    parent = "eth0"                     // the host's interface
    ipv4 {
      subnet = "192.168.1.0/24"
      gateway = "192.168.1.1"           // your router
      ipRange = "192.168.1.224/27"      // optional: for services without a fixed address
    }
  }
}
services {
  ["dns"] {
    image = "example.com/dns:1"
    networks { ["lan"] { ipv4Address = "192.168.1.53" } }
  }
}
```

`ipvlan` is the same, but containers share the parent's MAC address, for networks that allow one per port. `ipv6`, `ipv6Address` and `macAddress` work alike; `subnet` and `ipRange` without the other fields also fix the addresses of a plain bridge network.

Know this first:

- **Nothing can tell whether another machine already uses an address.** Keep fixed addresses and `ipRange` out of your router's DHCP pool.
- Keep fixed addresses outside `ipRange`, or the engine may hand one out first.
- **The host itself cannot reach a macvlan or ipvlan container**, nor the container the host. Test from another machine.
- Ports are not published: connect to the container's own address.
- Docker and Podman give a subnet to one network. To share it between stacks, declare the network in one and as `external` in the others: a fixed address is checked against its subnets. Create a hand-made external network with `--subnet`, or Docker refuses fixed addresses on it.
- On Podman, names do not resolve on macvlan or ipvlan. Attach `default` too when services must find each other.
- With a second network attached, the engine decides which carries the default route.
- `parent` must exist; make a VLAN interface on the host first. `plan` checks it where Dill runs on the host outside a container. Elsewhere the engine refuses when the network is created, before any container changes. (Docker creates `eth0.10` itself if `eth0` exists.)
- A subnet that another network of the engine overlaps is refused at `plan`.
- `macvlan` and `ipvlan` need a rootful engine, and Podman 5 or newer.

## Share another service's network

Set `network { service = "vpn" }` on the consumer, and publish ports on the owner, here `vpn`. Dill adds a required dependency and attaches the consumer to the owner's container.

- The consumer cannot set ports or networks. Neither side can be privileged or have hooks. The owner cannot itself share a network.
- Replacing the owner, also for a changed [secret](secrets.md), replaces every consumer, so expect downtime. A selection that leaves out a live consumer is refused.
- `up`, `rm`, `down` and `teardown` also go by the networks the containers use now, so a consumer goes before its owner even if the recipe no longer says they share one. A container that uses the owner's network and is not removed or replaced with it (another stack's, one not selected, or one kept without `--prune`) stops the command before it changes anything. `rm` keeps the owner of a consumer that runs.
- If the engine or process fails after consumers are removed, the stack stays incomplete: run `plan`, then `up`.
- A container that shares a network is left without one when the owner restarts. `restart` of the owner, `start` of a stopped one and an `up` that restarts it restart its running consumers after it. `stop` and `down` take consumers first.
- An engine that restarts the owner by itself does not do that, and after its own restart it may fail to start a consumer before the owner runs. `dill restart <consumer>` puts it right.
- Do not restart, rename or attach containers to the owner by hand during a deploy.
