---
title: Keep data
description: Mount volumes and folders, require a storage marker and save data before updates.
---

Put data where it survives an update.

## Mount a volume or a folder

:::caution
Some images keep data in places you did not mount, in unnamed volumes. After **Down**, the next deploy starts them empty, so mount a volume for all data you care about.
:::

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
    healthcheck { test { "pg_isready"; "-U"; "postgres" } }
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
| `volume = "database"` | Data the app owns. Declare it in `volumes`; the host names it `photos_database` |
| `bind = "/srv/photos"` | A folder that is already on the host |
| `bind = "./config"` | A folder beside the recipe |
| `tmpfs = true` | Temporary files in memory |

A folder named by its full path must exist, or the deploy fails. Brine makes a missing `./` folder, owned by root.

## Require a storage marker

A NAS that is not mounted looks like an empty folder. A marker file on it stops the app from starting there.

1. Make the file once:

   ```sh
   printf nas-photos > /mnt/nas/photos/.dill-storage
   ```

2. Require it on the mount:

   ```pkl
   mounts {
     ["/data"] {
       bind = "/mnt/nas/photos"
       expect { id = "nas-photos" }
     }
   }
   ```

Read [what happens when storage is late](/stacks/keep-running/#wait-for-late-storage) before you rely on it.

## Save data before updates

Add a [`snapshot` block](/backups/data/) with a command that you write. It runs before an update changes the image, and in a [scheduled backup](/backups/daily/).

<details>
<summary>Use a volume that exists, or set a folder's owner</summary>

Write `["database"] { ownership = "external"; engineName = "old_data" }` in `volumes`. Brine never creates or removes it.

For another owner of a `./` folder, add `owner { uid = 999; gid = 999 }` to the mount.

A volume takes `expect` too, but it must exist and hold the file already.

</details>

<details>
<summary>Snapshots with <code>dill up</code></summary>

Plain `dill up` saves nothing and refuses such an update. To go on, pass `--skip-snapshots` with the service's name.

</details>
