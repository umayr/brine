---
title: Plan and deploy
description: See what a deploy changes before it runs, then watch it happen.
---

Press **Plan** on a stack. Brine shows each container it would create, replace or
remove, field by field, and changes nothing yet.

![A plan that replaces one container, with the changed image marked](shot:plan)

```pkl
amends "dill:schema@%VERSION%"

name = "photos"
services {
  ["web"] { image = "nginx:1.29"; ports { ["web"] { target = 80; published = 8080 } } }
}
```

| You see | It means |
|---|---|
| **Deployed** | Every container runs what you asked for |
| **Unknown** | Brine could not find out. [Look first](/dill/failures/), then **Unblock** |
