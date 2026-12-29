---
title: Why Pkl
description: Make many apps from one list, set your own rules, copy a stack to test it, and see mistakes before a deploy.
---

Write a stack once, in a language that can repeat, calculate and check.

Compose files are YAML: they hold values, and you copy the rest. Brine uses [Pkl](https://pkl-lang.org), a small language made for configuration.

## Make many apps from one list

This whole file runs three apps, each with a port, a volume and a health check:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "library"

local apps = new {
  ["sonarr"] { tag = "4.0.20"; port = 8989 }
  ["radarr"] { tag = "7.1.2"; port = 7878 }
  ["lidarr"] { tag = "3.1.6"; port = 8686 }
}

services {
  for (app, it in apps) {
    [app] {
      image = "lscr.io/linuxserver/\(app):\(it.tag)"
      memLimit = 1.gib
      ports { ["web"] { target = it.port; published = it.port } }
      mounts { ["/config"] { volume = app } }
      healthcheck { test = "curl -f http://127.0.0.1:\(it.port)/ping" }
    }
  }
}
volumes { for (app, _ in apps) { [app] {} } }
```

A fourth app is one more line. A new memory limit for all of them is one number.

## Set your own rules

Put what you always want in one file of your [Git repository](/recipes/sharing/):

```pkl title="shared/house.pkl"
extends "dill:schema@%VERSION%"

local const hasFixedVersion = (s: Service) -> !s.image.endsWith(":latest")
local const hasHealthCheck = (s: Service) -> s.healthcheck != null

services: Mapping<String, Service(hasFixedVersion, hasHealthCheck)>
```

A stack that starts with `amends "../shared/house.pkl"` must follow them. With `:latest`, the deploy is refused before it starts:

```text
Type constraint `hasFixedVersion` violated.
Value: new dill#Service { image = "ghcr.io/example/blog:latest"; …
```

## Try a change on a copy

Take the real stack, and write only what is different:

```pkl title="shop/compose.pkl"
amends "dill:schema@%VERSION%"

name = "shop"
services {
  ["web"] {
    image = "ghcr.io/example/shop:1.2"
    memLimit = 1.gib
    ports { ["web"] { target = 80; published = 8080 } }
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
  }
}
```

```pkl title="shop-test/compose.pkl"
amends "../shop/compose.pkl"

name = "shop-test"
services {
  ["web"] {
    image = "ghcr.io/example/shop:1.3"
    ports { ["web"] { published = 8081 } }
  }
}
```

The copy has its own containers, volumes and network. Everything else follows `shop`.

## Catch mistakes before a deploy

Each of these is valid in a Compose file:

| You write | Compose | Brine |
|---|---|---|
| `restart: allways` | Accepts it. The container never starts | `Expected value of type "no"\|"always"\|"on-failure"\|"unless-stopped"` |
| `mem_limit: 512` | Reads it as 512 bytes | `Expected value of type DataSize`. Write `512.mib` |
| `VERSION: 1.10` | Sends `1.1` | `Expected value of type String`. Write `"1.10"` |
| `image: nginx:${TAG}`, with no `TAG` | Warns, and uses no tag | `The stack needs the variable TAG` |
| Port 8080 in two services | Accepts it. The second one fails | `both publish host port 8080/tcp` |

Brine underlines the first three while you type.

![The editor with an error on a line](shot:editor-error)

## Know what it costs

- **You learn a new syntax.** It takes a few minutes: [Write a recipe](/recipes/basics/).
- **Examples on the web are in YAML.** Do not rewrite them. [Paste the Compose file](/start/from-compose/), and Brine converts it.

You install nothing. Pkl is inside Brine and `dill`. Next, [see what a recipe can do](/start/showcase/).

<details>
<summary>Is it safe to run a language?</summary>

A stack file can calculate, but it cannot act. In Brine it cannot use the network, run a command or read files outside its folder or repository. The same file and variables always give the same stack.

</details>

<details>
<summary>Why not check the YAML instead?</summary>

A schema for YAML looks at one value at a time. It cannot see that two services want the same port, or put a type on `${PORT}`, which is only text. It cannot repeat a service from a list either. Pkl does all three, and has an editor, documentation and a community already.

</details>
