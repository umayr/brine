---
title: Keep data
description: Volumes, host folders, storage markers and snapshots in a recipe.
---

Here you learn where to put data so that it survives an update, and how to guard it.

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

A `bind` folder must exist, or the deploy fails. The exception is a `./` folder that
Brine sends to a host: it makes it, owned by root. For another owner, add
`owner { uid = 999; gid = 999 }`.

To use a volume that exists already, write
`["database"] { ownership = "external"; engineName = "old_data" }`.
Brine never creates or removes it.

:::caution
Some images keep data in places you did not mount, in unnamed volumes. After **Down**, the
next deploy starts them empty, so mount a volume for all data you care about.
:::

## Storage markers

A NAS that is not mounted looks like an empty folder. A marker stops an app from
starting on it.

1. Mount the storage, then make the file on it once:

   ```sh
   printf nas-photos > /mnt/nas/photos/.dill-storage
   ```

2. Require it in the recipe:

   ```pkl
   mounts {
     ["/data"] {
       bind = "/mnt/nas/photos"
       expect { id = "nas-photos" }
     }
   }
   ```

A deploy stops with nothing changed if the file is missing or holds another text. After a
reboot, the engine does not start the app while the file is missing, and
[Brine starts it later](/stacks/keep-running/).

A volume takes `expect` too. It cannot be new: create and mark it first. A marker does
not notice storage that disappears while the app runs.

This reboot guard is not for stacks with a privileged or shared-network service, or for
volumes before Podman 5.4. On Podman, `expect` fails on an NFS volume: mount it on the
host and use `bind`.

## Snapshots

A `snapshot` block saves a service's data before an update changes its image. You write
the command; it runs in a container of its own.

```pkl
snapshot {
  image = "docker.io/library/alpine:3.22"
  save { "sh"; "-c"; "tar -cf /copies/${DILL_SNAPSHOT_ID:?}.tar -C /data ." }
  restore { "sh"; "-c"; "tar -tf /copies/${DILL_SNAPSHOT_ID:?}.tar >/dev/null && find /data -mindepth 1 -delete && tar -xf /copies/${DILL_SNAPSHOT_ID:?}.tar -C /data" }
  mounts {
    ["/data"] { volume = "data" }
    ["/copies"] { bind = "/srv/copies" }
  }
  keep { count = 5 }
}
```

The service stops while `save` runs, unless `saveWhile = "running"`, as for a database
dump. If `save` fails, the update stops and the old container stays.

Without `restore` you cannot restore. If the folder has a marker, `restore` must not
delete that file.

`keep` only marks old snapshots as expired. A `remove` command deletes their stored
copies for good, and must succeed only when nothing is left of that ID. To restore, see
[back up data](/backups/data/). Plain `dill` takes no snapshots.
