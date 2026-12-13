# Managed and external networks

Services attach to named networks declared in `config.networks`. Without any `networks` on a service, Dill keeps its original behaviour: one implicit bridge network named after the stack, with the service name as DNS alias. That default is unchanged and legacy configs plan with no differences.

## Declarations

| `ownership` | Meaning |
|---|---|
| `"managed"` (default) | Dill creates a bridge network named `<stack>_<name>` with labels `dill.managed=true`, `dill.stack=<stack>`, `dill.network=<name>`. An existing network of that name is reused only if all three labels match and the driver is bridge; otherwise Dill stops and leaves it alone. |
| `"external"` | The network must already exist as `engineName` (default: `name`). Dill only inspects it and attaches containers. It never creates, relabels, modifies or deletes it. |

Only the bridge driver is supported. `driver` may be omitted or `"bridge"` on managed networks and must be omitted on external ones. `engineName` is valid only on external networks. Declaration names are unique and referenced by `NetworkAttachment.network`. The engine's built-in `bridge`, `host` and `none` networks cannot be declared; use a user-defined bridge. IPAM, static addresses, driver options and `macvlan`/`ipvlan` are not supported and are not silently ignored.

## Attachments and aliases

A service lists `NetworkAttachment { network, aliases }` entries. Dill connects the container to all of them when it is created. Managed networks also resolve the service name; external networks resolve only the aliases you list, so a shared network is never polluted with generic service names. The engine always resolves the container name. Attachments cannot be combined with `networkMode` or `networkOwner`; the namespace owner itself may have attachments.

The attachment set and aliases are part of the service hash: adding, removing or changing one recreates that service, and `dill plan` shows it per network, for example `network.lab_backend: "" -> attached aliases=db`. Declaration order is not significant. A container that was attached by hand to another network is reported as drift and recreated.

## Engine requirements

A service with more than one attachment needs Docker, or Podman 5 or newer. On Podman 4 a container's `resolv.conf` lists one DNS server per network and only the first answers, so names on its other networks do not resolve. Dill reads the Podman server version from the API and rejects such a service in `plan` and `up`, before anything is created, naming the service and version. A single attachment (managed or external) works on Podman 4.

## Preflight and lifecycle

`dill plan` and `dill up` verify every attached network before any mutation: a missing external network, or a managed name owned by someone else, fails with the network and service named. The plan lists `create managed`, `reuse managed` or `reuse external` per network. Managed networks are created lazily just before the first container that needs them.

`down`, `teardown` and `rm` never delete networks. Managed networks are retained, as today (see [lifecycle failures](lifecycle-failures.md)), and external networks are never touched. Remove a retained managed network manually after verifying that nothing else uses it.

Qualified, disposable and broker-guarded profiles reject network declarations and attachments. Operations that qualify a container by exactly one stack network (named operations, prepared updates) refuse containers with additional attachments.

## Inspect

The host-agent inspect profile adds `attachments: [{network, aliases}]` next to the existing `networks` list. Aliases are the engine's raw values, including the short container ID the engine adds.
