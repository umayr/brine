# Networks

With no `networks`, every service joins one bridge network named after the stack and resolves the others by service name. To use several, or one that already exists, declare them:

```pkl
networks {
  new Network { name = "backend" }                                            // <stack>_backend, created by Dill
  new Network { name = "edge"; ownership = "external"; engineName = "proxy" } // must exist
  new Network { name = "db"; internal = true }                                // no outside connectivity
}
services {
  ["api"] {
    image = "example.com/api:1"
    networks {
      new NetworkAttachment { network = "backend"; aliases { "api-internal" } }
      new NetworkAttachment { network = "edge"; aliases { "api" } }
      new NetworkAttachment { network = "default" }                           // also the stack network
    }
  }
}
```

Properties: [recipe reference](recipe.md#network). Example: [`examples/networks`](../examples/networks/compose.pkl).

## Rules

- **Managed** networks are bridge only, created just before first use, and labelled. An existing one is reused only if the labels, driver and `internal` flag match; Dill never recreates or relabels it.
- **External** networks are only inspected. A missing one fails `plan` and `up` before anything is created.
- Managed networks resolve service names and aliases; external ones only the aliases you list. Container names always resolve.
- Changing attachments, aliases, `engineName` or `internal` recreates the attached services. `plan` shows it per network. A container attached to another network by hand is recreated.
- More than one attachment on a service needs Docker or Podman 5+. Podman 4 is refused at `plan` and `up`.
- `down` and `rm` keep networks. `teardown` removes the stack's managed ones when nothing is attached, never external ones.
- Not supported: IPAM, static addresses, driver options, `macvlan`, `ipvlan`, declaring `bridge`, `host` or `none`.

`networkMode = "host"` or `"none"` cannot be combined with `ports`, `networks` or `networkOwner`.

## Share another service's network

Set `networkOwner = "vpn"` (a service name) on the consumer, and publish ports on the owner. Dill adds a required dependency and attaches the consumer to the owner's container.

- The consumer cannot set ports, networks or `networkMode`. Neither side can be privileged, have secrets or have hooks. The owner cannot itself share a network.
- Replacing the owner replaces every consumer, so expect downtime. A selection that leaves out a live consumer is refused.
- If the engine or process fails after consumers are removed, the stack stays incomplete: run `plan`, then `up`.
- `start` and `restart` refuse the owner and its consumers; use `up`. `stop` and `down` take consumers first.
- Do not restart, rename or attach containers to the owner by hand during a deploy.
