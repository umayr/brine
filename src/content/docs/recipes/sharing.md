---
title: Share files between recipes
description: Import shared pieces, amend your own templates and use files from a Git repository.
---

Here you write something once and use it in several stacks.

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

In a list, `{ … }` adds to what the template has. To replace the list, write
`dns = new Listing { "192.168.1.10" }`. This holds for `command`, `capAdd` and every
other list. To remove a mount's volume and use a folder, write
`["/data"] { volume = null; bind = "/srv/data" }`.

`services { default { restart = "always" } }` sets something for every service that does
not set it.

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

A stack [from Git](/stacks/git/) can import `.pkl` files from anywhere in its repository.
Other stacks can import only from their own folder.

![A Git repository's page with its stacks](shot:git-repository)

- Only `import` of a `.pkl` file that Git tracks works. Links, submodules, `read("../x")`
  and other repositories do not.
- A change to a shared file changes each stack that imports it. With auto-deploy on,
  they deploy.
- With `import*`, every new commit counts as a change.
- Change a shared file in the repository, not in Brine's editor.
- A variable that only the template reads still belongs to the stack.
