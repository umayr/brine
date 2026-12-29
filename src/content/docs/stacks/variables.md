---
title: Set variables and add files
description: Set values your recipe reads and add config files that your app mounts.
---

Keep settings and config files outside your recipe.

## Set a variable

:::caution
Brine stores variables as plain text, and plans show them. Put passwords and keys in [secrets](/stacks/secrets/).
:::

1. Open the stack's **Variables** tab.
2. Type a name and value and press **Add variable**. If the recipe already reads it, type the value and press **Save**.
3. Press **Plan** and apply. Saving alone deploys nothing.

Names are capital letters, digits and `_`, and start with a letter. Read one in the recipe:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "notes"
services {
  ["web"] {
    image = "nginx:1.29"
    ports { ["web"] { target = 80; published = dill.variable("PORT", 8080) } }
    healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
    environment {
      ["DOMAIN"] = dill.required("DOMAIN")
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

To share one between stacks, add it in **Settings → Variables**. A stack's own variable wins.

## Add files your app mounts

Other users on the host can read these files, so keep secrets out.

1. In [the editor](/stacks/editor/), press **Add file**, then **New** or **Upload**. A Git stack uses files from its repository.
2. Mount the file by a relative path.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "web"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
    mounts {
      ["/etc/nginx/conf.d/default.conf"] { bind = "./nginx.conf"; readOnly = true }
    }
  }
}
```

Each deploy copies your files to the host and restarts the services that use a changed one.

## Folders your app writes

:::caution
[Brine's own backup](/backups/brine/) leaves out these folders. [Back them up](/backups/daily/) yourself.
:::

A source such as `./data` is a folder in the stack's folder on the host:

| Host | The stack's folder |
|---|---|
| The one Brine runs on | `local-agent/stacks/STACK/` in Brine's data folder, usually `/var/lib/brine` |
| A [paired host](/hosts/add/) | `/var/lib/brine-agent/deploy/stacks/STACK/` |

Brine creates a missing folder and never empties or removes it, even if you delete the stack.

A first deploy may say `data_left_behind` or that a mount would move. Your data is in an old folder. Stop the containers, move it to the path in the message, and deploy again.

<details>
<summary>A deploy says <code>bind_conflict</code>, or a file is missing</summary>

`bind_conflict` means that a file on the host differs, and Brine did not put it there. Move or delete the named file.

The plan warns about a missing `nginx.conf`, which would become an empty folder. A file you removed from the stack is removed on the host if nothing changed it.

</details>

<details>
<summary>A file is refused, or a script does not run</summary>

- Uploaded files are not executable. Run a script through its program, such as `sh /scripts/start.sh`.
- A stack holds up to 128 files and 4 MiB, `.pkl` files included, in at most 8 folder levels.
- Each name starts with a letter or a digit.

</details>
