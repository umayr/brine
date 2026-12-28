---
title: How a recipe is written
description: The shape of a Brine recipe, the first line, variables, and enough Pkl for someone who knows YAML.
---

A recipe is one file that says what a stack runs. You can read and write one even if
you only know YAML.

## A whole recipe

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
services {
  ["web"] {
    image = "docker.io/library/nginx:1.29"
    ports { ["web"] { target = 80; published = 8080 } }
    mounts { ["/usr/share/nginx/html"] { volume = "pages" } }
  }
}
volumes {
  ["pages"] {}
}
```

`name` names the stack. `services` are the containers. `volumes`, `networks`, `secrets`
and `jobs` sit beside them. Every setting is in [all recipe fields](/recipes/fields/).

## Pkl for someone who knows YAML

The language is [Pkl](https://pkl-lang.org). Indentation means nothing; braces do.

| YAML | Pkl |
|---|---|
| `image: nginx` | `image = "nginx"` |
| `web:` and an indented block | `["web"] { … }` |
| `- a` and `- b` | `{ "a"; "b" }` |
| `# comment` | `// comment` |
| `512m`, `30s` | `512.mib`, `30.s` |
| `${TAG}` | `\(dill.variable("TAG", "latest"))` inside a string |

Put two settings on one line with `;`. Things with a name, such as services, ports and
volumes, are entries under `["name"]`. A field that does not exist is an error, so a
typing mistake is found before anything runs.

The editor completes field names and underlines mistakes as you type.

![The editor with a completion list open on a field](shot:editor)

## Write a thing once

Two pieces of Pkl let services share settings:

- `local` names a value for this file only. It is not part of the stack.
- `(name) { … }` is a copy of `name` with the changes in the braces.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "library"

local base: Service = new {
  image = "unset" // each copy sets its own
  restart = "always"
}

services {
  ["books"] = (base) { image = "ghcr.io/example/books:2.4" }
  ["music"] = (base) { image = "ghcr.io/example/music:1.8" }
}
```

A `Service` must have an `image`, so `base` holds one that both copies replace.

## The first line

`amends "dill:schema@%VERSION%"` says which version the recipe was written for. A newer
Brine still reads it, and nothing is deployed again. An older one refuses it and tells
you to upgrade.

If a release can no longer read an old version, the message names the version to write.
Change the line, fix what Brine points at, then read the plan. It should change nothing.

Raise the version when you use a setting that is new in a later release.

## Variables

A variable is a value you set on the stack, outside the recipe. Set it on the
[**Variables** tab](/stacks/variables/), and read it with `dill:helpers`:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "notes"
services {
  ["web"] {
    image = "docker.io/library/nginx:\(dill.variable("TAG", "alpine"))"
    ports { ["web"] { target = 80; published = dill.variable("PORT", 8080) } }
    environment {
      ["DOMAIN"] = dill.required("DOMAIN")
    }
  }
}
```

| Function | You get |
|---|---|
| `dill.variable("PORT", 8080)` | The variable, or 8080. The result has the same type: text, whole number or true/false |
| `dill.required("DOMAIN")` | The variable. Without it the recipe is refused |
| `dill.optional("TZ")` | The variable, or `null` |

A variable's name starts with a capital letter, then capital letters, digits or `_`.
Anyone who can inspect a container can read its environment, so keep passwords in
[secrets](/stacks/secrets/).

Without Brine, `dill` reads the variable `PORT` from `DILL_VAR_PORT` in its
environment: `DILL_VAR_PORT=9000 dill up`.

## What a recipe can read

A recipe never uses the network. It can import files in the stack's folder, or tracked
files of its [Git repository](/recipes/sharing/#files-in-a-git-repository). `https:`
addresses and other Pkl packages are refused.
