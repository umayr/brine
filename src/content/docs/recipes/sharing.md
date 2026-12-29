---
title: Share files between recipes
description: Import shared pieces, amend your own templates and use files from a Git repository.
---

Write something once and use it in several stacks.

In Brine, stacks that share a file come from one [Git repository](/stacks/git/). Any other stack reads only its own folder.

| You want | Make |
|---|---|
| A value or function | A file that recipes `import` |
| A stack that others change a little | A template they `amends` |
| A short stack with a few settings of your own | A template that `extends` the schema |

## Import a function

```pkl title="shared/web.pkl"
import "dill:schema"

function app(image_: String, port: Int): schema.Service = new {
  image = image_
  ports { ["web"] { target = 80; published = port } }
  healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
}
```

```pkl title="blog/compose.pkl"
amends "dill:schema@%VERSION%"
import "../shared/web.pkl"

name = "blog"
services { ["web"] = web.app("docker.io/library/nginx:alpine", 8080) }
```

## Amend a template

1. Write a recipe with parts left to fill in:

   ```pkl title="shared/site.pkl"
   amends "dill:schema@%VERSION%"

   services {
     ["web"] {
       image = "docker.io/library/nginx:alpine"
       memLimit = 128.mib
     }
   }
   ```

2. Amend it in each stack:

   ```pkl title="shop/compose.pkl"
   amends "../shared/site.pkl"

   name = "shop"
   services {
     ["web"] {
       memLimit = 256.mib
       ports { ["web"] { target = 80; published = 8081 } }
     }
   }
   ```

## Files in a Git repository

A stack from Git can `import` or `amends` `.pkl` files from anywhere in its repository.

![A Git repository's page with its stacks](shot:git-repository)

- Change a shared file in the repository, not in Brine's editor.
- A change reaches each stack that imports it. With auto-deploy on, they deploy.
- Set a variable on each stack, even if only the shared file reads it.

<details>
<summary>Change a list, a volume or a default of a template</summary>

| You want | Write |
|---|---|
| Add to a list, such as `command` or `capAdd` | `dns { "192.168.1.11" }` |
| Replace a list | `dns = new Listing { "192.168.1.10" }` |
| Use a folder in place of a volume | `["/data"] { volume = null; bind = "/srv/data" }` |
| Set something for every service that does not set it | `services { default { restart = "always" } }` |

</details>

<details>
<summary>Give a template its own settings</summary>

```pkl title="shared/app.pkl"
open module app

extends "dill:schema@%VERSION%"

hidden appImage: ImageReference
hidden port: Int = 8080

services {
  ["web"] {
    image = appImage
    ports { ["web"] { target = 80; published = module.port } }
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
  }
}
```

```pkl title="books/compose.pkl"
amends "../shared/app.pkl"

name = "books"
appImage = "ghcr.io/example/books:2.4"
```

`hidden` keeps the setting out of the stack itself. The editor completes these names.

</details>

<details>
<summary>When a shared file is not found, or changes are odd</summary>

Only `.pkl` files that Git tracks work. Links, submodules, `read("../x")` and other repositories do not. With `import*`, every new commit counts as a change.

</details>
