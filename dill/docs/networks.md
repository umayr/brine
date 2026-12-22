# Managed and external networks

Services attach to named networks declared in `config.networks`. Without any `networks` on a service, Dill keeps its original behaviour: one implicit bridge network named after the stack, with the service name as DNS alias. That default is unchanged and legacy configs plan with no differences.

## Declarations

| `ownership` | Meaning |
|---|---|
| `"managed"` (default) | Dill creates a bridge network named `<stack>_<name>` (or `engineName` when set) with labels `dill.managed=true`, `dill.stack=<stack>`, `dill.network=<name>`. An existing network of that name is reused only if all three labels match, the driver is bridge and its internal flag equals the declaration; otherwise Dill stops and leaves it alone. |
| `"external"` | The network must already exist as `engineName` (default: `name`). Dill only inspects it and attaches containers. It never creates, relabels, modifies or deletes it. |

Only the bridge driver is supported. `driver` may be omitted or `"bridge"` on managed networks and must be omitted on external ones. `internal = true` (managed only) creates the network without external connectivity; an existing network with a different internal flag is refused with an actionable error, never recreated or removed. `engineName` on a managed network fixes the engine name (for example to keep a name other tools expect); ownership rules are unchanged, so a pre-existing network of that name without matching labels is refused before anything is created. Explicit engine names must be unique across declarations. Declaration names are unique and referenced by `NetworkAttachment.network`. The name `default` is reserved (see below). The engine's built-in `bridge`, `host` and `none` networks cannot be declared; use a user-defined bridge. IPAM, static addresses, driver options and `macvlan`/`ipvlan` are not supported and are not silently ignored.

## The implicit network as `default`

Services without `networks` join the implicit per-stack network `<stack>`. To stay on it while also joining declared networks, attach to the reserved name `default`: `new NetworkAttachment { network = "default"; aliases { "gw" } }`. It needs no declaration, resolves the service name like any managed network, and is created by Dill before any service starts, so it is never listed in the plan. Compose `networks: [default, back]` imports to exactly this. Adding or removing the attachment changes the service hash and shows as `network.<stack>` in the plan.

## Host and none modes

`networkMode = "host"` and `"none"` are validated when the config loads: the service must not declare `ports` (engines silently ignore them), `networks` or `networkOwner`. `networkMode` accepts only `"bridge"`, `"host"` and `"none"`; use `networks` for named networks and `networkOwner` for a shared namespace.

## Attachments and aliases

A service lists `NetworkAttachment { network, aliases }` entries. Dill connects the container to all of them when it is created. Managed networks also resolve the service name; external networks resolve only the aliases you list, so a shared network is never polluted with generic service names. The engine always resolves the container name. Attachments cannot be combined with `networkMode` or `networkOwner`; the namespace owner itself may have attachments.

The attachment set and aliases are part of the service hash: adding, removing or changing one recreates that service, and `dill plan` shows it per network, for example `network.lab_backend: "" -> attached aliases=db`. Declaration order is not significant. A container that was attached by hand to another network is reported as drift and recreated.

## Engine requirements

A service with more than one attachment needs Docker, or Podman 5 or newer. On Podman 4 a container's `resolv.conf` lists one DNS server per network and only the first answers, so names on its other networks do not resolve. Dill reads the Podman server version from the API and rejects such a service in `plan` and `up`, before anything is created, naming the service and version. A single attachment (managed or external) works on Podman 4.

## Preflight and lifecycle

`dill plan` and `dill up` verify every attached network before any mutation: a missing external network, or a managed name owned by someone else, fails with the network and service named. The plan lists `create managed`, `create managed internal`, `reuse managed` or `reuse external` per network. Changing a network's `internal` or `engineName` changes the hash of every service attached to it; for an existing network with a different internal flag the plan fails instead of recreating it. Managed networks are created lazily just before the first container that needs them.

`down`, `teardown` and `rm` never delete networks. Managed networks are retained, as today (see [lifecycle failures](lifecycle-failures.md)), and external networks are never touched. `down` names each declared managed network it keeps. Remove a retained managed network manually after verifying that nothing else uses it.

Qualified, disposable and broker-guarded profiles reject network declarations and attachments. Operations that qualify a container by exactly one stack network (named operations, prepared updates) refuse containers with additional attachments.

## Inspect

The host-agent inspect profile adds `attachments: [{network, aliases}]` next to the existing `networks` list. Aliases are the engine's raw values, including the short container ID the engine adds.
