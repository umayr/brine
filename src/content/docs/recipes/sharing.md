---
title: Share files between recipes
description: Import shared pieces, amend your own templates and use files from a Git repository.
---

Write something once and use it in several stacks.

The shared files must be where each stack can read them. In Brine, stacks that share a
file come from one [Git repository](/stacks/git/); any other stack reads only its own
folder. The examples use a repository with a `shared` folder.

| You want | Make |
|---|---|
| A value or function that recipes use | A file they `import` |
| A stack that others change a little | A template they `amends` |
| A short stack with a few settings of your own | A template that `extends` the schema |

## Import pieces

```pkl title="shared/web.pkl"
import "dill:schema"

function app(image_: String, port: Int): schema.Service = new {
  image = image_
  ports { ["web"] { target = 80; published = port } }
}
```

```pkl title="blog/compose.pkl"
amends "dill:schema@%VERSION%"
import "../shared/web.pkl"

name = "blog"
services { ["web"] = web.app("docker.io/library/nginx:alpine", 8080) }
```

## Amend a template

A template is a recipe with parts left to fill in:

```pkl title="shared/site.pkl"
amends "dill:schema@%VERSION%"

services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    memLimit = 128.mib
  }
}
```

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

To change what the template has:

| You want | Write |
|---|---|
| Add to a list, such as `command` or `capAdd` | `dns { "192.168.1.11" }` |
| Replace a list | `dns = new Listing { "192.168.1.10" }` |
| Use a folder in place of a volume | `["/data"] { volume = null; bind = "/srv/data" }` |
| Set something for every service that does not set it | `services { default { restart = "always" } }` |

## Give a template its own settings

```pkl title="shared/app.pkl"
open module app

extends "dill:schema@%VERSION%"

hidden appImage: ImageReference
hidden port: Int = 8080

services {
  ["web"] {
    image = appImage
    ports { ["web"] { target = 80; published = module.port } }
  }
}
```

```pkl title="blog/compose.pkl"
amends "../shared/app.pkl"

name = "blog"
appImage = "docker.io/library/nginx:alpine"
```

`hidden` keeps the setting out of the stack itself. The editor completes these names.

## Files in a Git repository

A stack from Git can use `.pkl` files from anywhere in its repository, with `import` or
`amends`.

![A Git repository's page with its stacks](shot:git-repository)

- Only `.pkl` files that Git tracks work. Links, submodules, `read("../x")` and other
  repositories do not.
- A change to a shared file changes each stack that imports it. With auto-deploy on,
  they deploy.
- With `import*`, every new commit counts as a change.
- Change a shared file in the repository, not in Brine's editor.
- You set a variable on each stack, even if only the shared file reads it.
