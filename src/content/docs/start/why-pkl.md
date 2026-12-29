---
title: Why Pkl
description: Why stacks are written in Pkl and not in YAML, and what that costs you.
---

You write a stack in [Pkl](https://pkl-lang.org) instead of YAML, so that a mistake stops you, not your app.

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

## Write it once

Name a value, use it twice, change it in one place:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "library"

local port = dill.variable("PORT", 8080)
local app: Service = new {
  image = "unset"
  restart = "always"
  memLimit = 512.mib
  healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
}

services {
  ["books"] = (app) {
    image = "ghcr.io/example/books:2.4"
    ports { ["web"] { target = 80; published = port } }
  }
  ["comics"] = (app) {
    image = "ghcr.io/example/comics:1.8"
    ports { ["web"] { target = 80; published = port + 1 } }
  }
}
```

`port` is a number, so `port + 1` works, and `PORT=abc` is refused.

## Trust what you read

A stack file can calculate, but it cannot act. In Brine it cannot use the network, run a command or read files outside its folder or repository. The same file and variables always give the same stack.

## Know what it costs

- **You learn a new syntax.** It takes a few minutes: [Write a recipe](/recipes/basics/).
- **Examples on the web are in YAML.** Do not rewrite them. [Paste the Compose file](/start/from-compose/), and Brine converts it.

You install nothing. Pkl is inside Brine and `dill`.

## Why not check the YAML?

A schema for YAML looks at one value at a time. It cannot see that two services want the same port, or put a type on `${PORT}`, which is only text. Pkl does both, and has an editor, documentation and a community already. That is why Brine did not invent a language either.
