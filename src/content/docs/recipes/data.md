---
title: Keep data
description: Volumes, host folders, storage markers and snapshots in a recipe.
---

Put data where it survives an update.

## Volumes and folders

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
volumes {
  ["database"] {}
}
services {
  ["db"] {
    image = "docker.io/library/postgres:17"
    environment { ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db-password" }
    secrets { ["db-password"] {} }
    mounts {
      ["/var/lib/postgresql/data"] { volume = "database" }
      ["/import"] { bind = "/srv/photos"; readOnly = true }
    }
  }
}
secrets { "db-password" }
```

| Mount | Use it for |
|---|---|
| `volume = "database"` | Data the app owns. Declare it in `volumes`; on the host it is `photos_database` |
| `bind = "/srv/photos"` | A folder that is already on the host |
| `bind = "./config"` | A folder beside the recipe |
| `tmpfs = true` | Temporary files in memory |

A folder you name by its full path must exist, or the deploy fails. Brine makes a
missing `./` folder, owned by root. For another owner, add
`owner { uid = 999; gid = 999 }` to the mount.

To use a volume that exists already, write
`["database"] { ownership = "external"; engineName = "old_data" }`.
Brine never creates or removes it.

:::caution
Some images keep data in places you did not mount, in unnamed volumes. After **Down**, the
next deploy starts them empty, so mount a volume for all data you care about.
:::

## Storage markers

A NAS that is not mounted looks like an empty folder. A marker file on the storage stops
an app from starting on it. Make the file once, then require it on the mount:

```sh
printf nas-photos > /mnt/nas/photos/.dill-storage
```

```pkl
mounts {
  ["/data"] {
    bind = "/mnt/nas/photos"
    expect { id = "nas-photos" }
  }
}
```

A volume takes `expect` too, but it must exist and hold the file already.
[What happens when the storage is late](/stacks/keep-running/#storage-that-is-late-after-a-reboot)
lists the limits.

## Snapshots

A `snapshot` block saves a service's data before an update changes its image, with a
command that you write. Plain `dill up` saves nothing and refuses such an update unless
you pass `--skip-snapshots` with the service's name.
[Save data before updates](/backups/data/) shows the whole block, and how to restore.
