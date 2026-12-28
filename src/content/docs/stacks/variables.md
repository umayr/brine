---
title: Variables and files
description: Set values your recipe reads, share them between stacks and add config files that your app mounts.
---

Keep settings such as a port or a domain outside your recipe, and add config files that your app reads.

## Set a variable

1. Open the stack's **Variables** tab.
2. For a new one, type its name and value and press **Add variable**. For one that the recipe reads and you have not set, type the value and press **Save**.
3. Press **Plan** and apply. Saving a variable deploys nothing.

![Variables of a stack](shot:variables)

:::caution
Variables are not secrets. Brine stores them as plain text, and they show in plans and container details, so use [secrets](/stacks/secrets/) for passwords and keys.
:::

Names are capital letters, digits and `_`, and start with a letter. Read them in the recipe:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "notes"
services {
  ["web"] {
    image = "nginx:1.29"
    ports { ["web"] { target = 80; published = dill.variable("PORT", 8080) } }
    environment {
      ["DOMAIN"] = dill.variable("APP_DOMAIN", "notes.example.com")
      ["LOG_LEVEL"] = dill.optional("LOG_LEVEL") ?? "info"
    }
  }
}
```

| Helper | If the variable is not set |
|---|---|
| `dill.variable` | Uses your default |
| `dill.required` | The plan fails |
| `dill.optional` | Gives `null` |

## Share variables between stacks

Add them under **Settings → Variables**. Every stack can read them, and they are sent to each host that runs a stack that uses them. A stack's own variable wins.

One value can be 16 KiB, and all variables of all stacks together 8 MiB.

## Add files your app mounts

Put a file such as `nginx.conf` in the stack and mount it by a relative path. In [the editor](/stacks/editor/), press **Add file**, then **New** or **Upload**. A Git stack takes its files from the repository.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "web"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    mounts {
      ["/etc/nginx/conf.d/default.conf"] { bind = "./nginx.conf"; readOnly = true }
    }
  }
}
```

- Other users on the host can read these files. Put keys and passwords in [secrets](/stacks/secrets/).
- Uploaded files are not executable. Run a script through its program, such as `sh /scripts/start.sh`.
- A stack holds up to 128 files and 4 MiB, `.pkl` files included, in at most 8 folder levels.
- Each name starts with a letter or a digit.

## Folders your app writes

A source such as `./data` is a folder inside the stack's own folder on the host:

| Host | The stack's folder |
|---|---|
| The one Brine runs on | `local-agent/stacks/STACK/` in Brine's data folder, usually `/var/lib/brine` |
| A [paired host](/hosts/add/) | `/var/lib/brine-agent/deploy/stacks/STACK/` |

Brine creates a missing folder and never empties or removes it. Deleting the stack leaves it too.

:::caution
[Brine's own backup](/backups/brine/) does not include these folders. [Back up what is in them](/backups/daily/).
:::

On each deploy, Brine copies your files there and restarts the services that use a changed one. A file you removed from the stack is removed there if nothing changed it.

The deploy is refused with `bind_conflict` if a file there differs and Brine did not put it there. Move or delete the named file. A missing `nginx.conf` would become an empty folder, so the plan warns you.

If a first deploy says `data_left_behind` or that a mount would move, your data is in an old folder. Stop the containers, move it to the new path that the message names, and deploy again.
