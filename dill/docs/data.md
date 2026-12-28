# Volumes and data

## What keeps data

| Command | Containers | Named volumes, bind mounts | Anonymous volumes |
|---|---|---|---|
| `up` (replace) | replaced | kept | carried to the new container |
| `down`, then `up` | removed, created | kept | **new and empty** |
| `teardown` | removed | kept | not reused |
| `teardown --delete-volumes` | removed | **managed volumes deleted** | not reused |

Nothing here backs up data.

## Declare volumes

Every named volume a service or job mounts must be declared:

```pkl
volumes {
  ["cache"] {}                                                            // managed: <stack>_cache
  ["db"] { ownership = "external"; engineName = "existing_postgres_data" }      // must exist
}
services {
  ["db"] {
    image = "postgres:17"
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
  }
}
```

- Dill never creates, labels or removes an external volume, and a missing one stops `up` before it creates anything.
- A managed volume is created with Dill's labels. One with an `engineName`, `driver`, `driverOptions` or `labels` is reused only if labels and settings match.
- A plain managed volume that already exists without labels (for example from Compose) is used as it is, stays unlabelled and is never deleted by Dill.
- Two declarations cannot end up with the same name on the engine; `dill validate` names both.
- `dill volumes` lists the volumes the stack owns.
- Do not remove volumes while a deploy runs.

## Anonymous volumes

An image can declare `VOLUME` paths. Where the recipe mounts nothing there, the engine creates an anonymous volume. When `up` replaces the container, the new one mounts the old volumes at the same paths; `plan` lists them and `up` prints each name before removing the old container. Docker does not record which volumes from before Docker 23 are anonymous, so any Docker volume named with 64 hex digits counts.

This works only while a container holds the volume. After `down`, or removing the container by hand, `up` starts empty. **Declare a volume for any data you care about.**

- A container with such a volume that fails to start is stopped and kept, and the next `up` continues from it. Docker restarts a kept `restart = "always"` container when its daemon restarts.
- If the new container cannot be created, or Dill is killed between removing and creating, no container holds the volume. The data stays under the printed name: declare it external to mount it. The same applies to the consumers of a replaced [network owner](networks.md#share-another-services-network).
- A job's anonymous volumes are removed with its container.

## Storage markers

An unmounted NAS leaves an empty folder, and a service would start on it. Put a marker file on the storage once, then require it:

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

A volume declaration takes `expect` too. Before creating or recreating a container, `up` reads the file through the engine and stops, with nothing changed, if it is missing, different or unreadable. Jobs with mounts and snapshot blocks are checked too. `start` and `restart` look the same way before they stop or start anything. Adding `expect` recreates nothing, and `plan` does not check.

**After a reboot** the engine starts containers itself, and storage can be late. So a container also gets the marker file, read-only, under `/.dill/storage`, as does each service that depends on it. While the file is missing, the engine refuses to start them. It does not try again: once the storage is there, run `dill start`, or let [Brine](../../docs/reliability.md) do it.

- A container made without the file, such as before you added `expect`, gets it only when `up` recreates it (`--force-recreate`). `plan` shows no difference.
- The engine sees that the file exists, not which ID is in it. `start` checks the ID.
- Not for a stack with a `privileged` service or one that shares another's network, which `start` refuses. Not for volumes on Podman before 5.4.
- To make Docker wait for the storage first, add `x-systemd.before=docker.service` and `x-systemd.mount-timeout=1min` to its line in `/etc/fstab`. After that minute Docker starts anyway.
- Podman reads a volume with a `device`, such as an NFS export, only while a container that runs has it mounted, so `expect` on one fails there. Mount the storage on the host and use a folder on it.
- No guard while a container runs.
- It shows what is mounted, not which device: a copy of the storage carries it.
- A volume that does not exist yet has no marker. Create and mark it first.
- A restore that empties the folder must not delete the marker.

## Delete a stack's data

`dill teardown --delete-volumes` **cannot be undone**. It lists each volume, asks, and deletes, without force, only volumes that the recipe names, that Dill made for this stack and that no container has.

Kept: external and unlabelled volumes, volumes the recipe does not name, bind mounts, drivers other than `local` or with driver options, Dill's state volumes and restore markers, and volumes that may hold stored snapshots. A volume the snapshot commands share with a service **is deleted**, with a warning.

- If any container of the stack could not be removed, no volume is.
- A stopped stack that shares a volume is not detected.
- Podman matches volume names by prefix, so a volume whose name begins another's is kept. If another volume turns out to be gone after a removal, the outcome is unknown and names it.
- Only the engine's refusal means a volume was kept. After any other error the outcome is **unknown** and the data may be partly gone: inspect the volume.

Networks are removed only if the stack owns them and no container, running or stopped, is attached. Images are removed only if no container uses them; `--force` also untags an image with other tags, but only the recipe's own tag. A removed shared tag is pulled again by the next deploy that needs it.

## A stack that moves

Brine can copy a stack's data to another host; `dill` has no command for it. Until that ends, and on the old host also after, an empty volume labelled `dill.move-mark` keeps the stack from starting: `up`, `start`, `restart`, `recover`, jobs and `teardown --delete-volumes` are refused and name the other host. `down`, `stop` and `rm` work. To use the old copy again, cancel the move in Brine. Removing the mark by hand lets the app run on both hosts.

## Snapshots

A `snapshot` block names a command that saves a service's data before an update changes its image. It runs in its own container on the stack network:

```pkl
snapshot {
  image = "postgres:17"
  saveWhile = "running"
  save { "sh"; "-c"; "pg_dumpall -h db -U postgres > \"/backups/${DILL_SNAPSHOT_ID:?}.sql\"" }
  mounts { ["/backups"] { volume = "backups" } }
  keep { count = 5 }
}
```

The command gets `DILL_SNAPSHOT_ID`, `DILL_SNAPSHOT_OPERATION`, `DILL_SNAPSHOT_STACK` and `DILL_SNAPSHOT_SERVICE`. Exit 0 means saved. With `saveWhile = "stopped"` (default) only this service stops; others sharing its volumes keep writing.

**Saves, restores and removals run only through Brine** (Dill's `host` package). `dill up` refuses to replace such a service on another image unless you pass `--skip-snapshots NAME`, which saves nothing. After `down`, `up` has no container to compare with and replaces without saving.

A save that fails or times out leaves the service on its old container and fails the deploy. If the snapshot container cannot be confirmed stopped, the service stays down and the outcome is unknown: stop the `dill-snapshot-…` container, then **Unblock** the request in Brine.

### Restore

`restore` is run like `save` while the service is stopped. The current data is saved first, and the service runs on the image the snapshot was taken from. **Data written after the snapshot is lost.** **A restore that does not succeed leaves the data unknown**: nothing, including `dill up` and `dill start`, starts the service until Brine restores it again (that snapshot or the safety save), or you choose **Keep data** there, or **Start fresh** after deleting the old data yourself. Stopping and removing still work. A service with anonymous volumes, or with volumes that a running container outside the restore also mounts, cannot be restored.

Verify the copy before deleting anything:

```pkl
save { "sh"; "-c"; "cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && tar -cf \"$f.tmp\" -C /data . && sha256sum < \"$f.tmp\" > \"$f.sha256\" && mv \"$f.tmp\" \"$f\"" }
restore { "sh"; "-c"; "cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && sha256sum < \"$f\" | cmp -s - \"$f.sha256\" && find /data -mindepth 1 -delete && tar -xf \"$f\" -C /data" }
```

### Remove stored copies

`keep` only marks old snapshots expired; without `remove`, Dill deletes no saved data. With it, copies of expired snapshots are deleted when a deploy asks. **This cannot be undone.**

```pkl
remove { "sh"; "-c"; "cd /backups && rm -f \"${DILL_SNAPSHOT_ID:?}.sql\"" }
```

Exit 0 only when nothing is left of that ID, also if it was already gone. The service's own volumes and binds are read-only to this command, so keep copies elsewhere, and put `expect` on that mount so an unmounted share does not look empty. Only snapshots saved with the block's current mounts and environment are removed.

Read-only is not a sandbox: the command can still write to anonymous volumes and other services' volumes it mounts, reach a database through a socket, and on Podman, or on Linux before 5.12, write to filesystems mounted below a read-only one.

`down`, `rm` and `teardown` keep snapshot records and the `localhost/dill-snapshot/` images that restores need. These images use disk space.

Exact behavior and limits are in the [`host` package documentation](../host/doc.go).
