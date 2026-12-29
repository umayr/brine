---
title: Write a recipe
description: The shape of a recipe, the Pkl you need if you know YAML, and variables.
---

Write one file, `compose.pkl`, that says what a stack runs. You need no Pkl yet.

## Copy this

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
services {
  ["web"] {
    image = "docker.io/library/nginx:1.29"
    ports { ["web"] { target = 80; published = 8080 } }
    healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
    mounts { ["/usr/share/nginx/html"] { volume = "pages" } }
  }
}
volumes {
  ["pages"] {}
}
```

1. Keep the first line. It says which version you write for.
2. Give the stack a `name`.
3. List its containers under `services`.
4. List its volumes under `volumes`.

Find every other setting in [All fields](/recipes/fields/).

## Translate from YAML

| YAML | Pkl |
|---|---|
| `image: nginx` | `image = "nginx"` |
| `web:` and an indented block | `["web"] { … }` |
| `- a` and `- b` | `{ "a"; "b" }` |
| `# comment` | `// comment` |
| `512m`, `30s` | `512.mib`, `30.s` |
| `${TAG:-latest}` | `\(dill.variable("TAG", "latest"))` inside a string |

Indent as you like; only the braces count. Put two settings on one line with `;`.

Press `Ctrl+Space` in the editor to see what fits.

![The editor with a completion list open on a field](shot:editor)

## Use variables

Read a value that you set on the stack's [**Variables** tab](/stacks/variables/):

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "notes"
services {
  ["web"] {
    image = "docker.io/library/nginx:\(dill.variable("TAG", "alpine"))"
    ports { ["web"] { target = 80; published = dill.variable("PORT", 8080) } }
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
    environment {
      ["DOMAIN"] = dill.required("DOMAIN")
    }
  }
}
```

| Write | To get |
|---|---|
| `dill.variable("PORT", 8080)` | The variable, or 8080 |
| `dill.required("DOMAIN")` | The variable, or an error if it is not set |
| `dill.optional("TZ")` | The variable, or nothing |

Name variables in capitals. Put passwords in [secrets](/stacks/secrets/), not here.

## Repeat nothing

Write shared settings once with `local`, and copy them with `(name) { … }`:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "library"

local base: Service = new {
  image = "unset" // each copy sets its own
  restart = "always"
  healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
}

services {
  ["books"] = (base) { image = "ghcr.io/example/books:2.4" }
  ["music"] = (base) { image = "ghcr.io/example/music:1.8" }
}
```

<details>
<summary>When to change the first line</summary>

A newer Brine still reads an older version, and deploys nothing again. Raise the version when you want a setting that is new. If Brine can no longer read yours, it names the version to write: change the line, fix what Brine points at, and check that the plan changes nothing.

</details>

<details>
<summary>What a recipe can read</summary>

Files in the stack's folder, and tracked files of its [Git repository](/recipes/sharing/#files-in-a-git-repository). It never uses the network, so `https:` addresses and Pkl packages are refused.

</details>

<details>
<summary>Variables without Brine</summary>

`dill` reads `PORT` from `DILL_VAR_PORT`: `DILL_VAR_PORT=9000 dill up`.

</details>
