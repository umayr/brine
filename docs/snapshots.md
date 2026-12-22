# Snapshots and restore

A service with a `snapshot` block has its data saved before an update replaces
it, and can have it put back. You write the command that saves and the one that
restores; Dill runs them and records what happened, and Brine shows it. It works
on the machine Brine runs on and on paired hosts whose agent reports it.

A snapshot is not a backup of your stack. The data goes wherever your command
puts it, which is often the same disk.

## A command in a container

```pkl
amends "package://pkg.ushd.ca/dill@0.31.0#/dill.pkl"

config {
  services {
    ["app"] {
      image = "docker.io/library/nginx:1.29"
      mounts { new VolumeMount { volume = "data"; target = "/data" } }
      snapshot {
        image = "docker.io/library/alpine:3.22"
        // The archive gets its name only once it and its checksum are written.
        save = List("sh", "-c", "cd /backups && f=$DILL_SNAPSHOT_ID.tar && tar -cf $f.tmp -C /data . && sha256sum < $f.tmp > $f.sha256 && mv $f.tmp $f")
        // Check the whole archive before anything is deleted.
        restore = List("sh", "-c", "cd /backups && f=$DILL_SNAPSHOT_ID.tar && sha256sum < $f | cmp -s - $f.sha256 && find /data -mindepth 1 -delete && tar -xf $f -C /data")
        mounts {
          new VolumeMount { volume = "data"; target = "/data" }
          new VolumeMount { volume = "backups"; target = "/backups" }
        }
        keep { count = 5 }
      }
    }
  }
  volumes {
    ["data"] {}
    ["backups"] {}
  }
}
```

The service is stopped while the command runs. `saveWhile = "running"` leaves it
running, as a database dump needs. Without `restore`, the service is saved but
cannot be restored.

Keep the checksum: listing an archive with `tar -tf` does not notice every cut,
so a restore could delete the data and then bring back only part of it. An
archive without its `.sha256` file is not restored. A failed save may leave a
`.tmp` file, which you can delete.

## A command on the host

For ZFS, LVM or a backup script you already have, list the script in the
[host helper](host-helper.md) and name it:

```pkl
snapshot = new HostSnapshot { host = "zfs-data"; keep { count = 5 } }
```

The script gets `BRINE_OPERATION` (`save` or `restore`) and
`BRINE_SNAPSHOT_ID`. A script marked `starts_services` cannot restore.

## When data is saved

Before an update or deploy replaces the service on another image, or creates it
again on a different one. The review lists each save, how long the service may
be stopped, and why one is not needed. "Update *service* without saving it"
leaves one out for that request only. No snapshot is taken on a schedule (for
daily backups, see [scheduled stack backups](stack-backups.md)), and the `dill`
command run by hand saves nothing.

## Restore

The stack's **History** tab lists the snapshots. **Restore data** opens a review;
you type the stack's name to apply it. It:

1. deploys the files of the last successful deploy, the whole stack, with the
   restored service on the image the snapshot was taken with;
2. saves a **safety copy** of the data as it is now;
3. stops the service and what depends on it, and runs `restore`.

**It brings back** what your `restore` command writes, and that image.

**It does not bring back** other volumes, other services' data, variables,
secrets or anything outside what the command covers. Your workspace and Git
repository are not changed. Everything written after the snapshot's time is
lost. No trigger, Git deploy, retry or failed update ever restores.

Afterwards, the next plain deploy or update runs the **current** recipe's image
on the restored data, saving it first. To stay on the older image, use **Go
back to this version** in History. Going back alone restores no data.

A snapshot needs its image on the host. Dill keeps it until the snapshot
expires. If it is gone, Brine says so and offers no restore until that exact
image is back.

A stack deleted and made again under the same name can find the earlier
stack's data unknown. Over the API, `accept-data` works as its first call; see
[Deploy a stack to a host](hosts.md#confirm-a-take-over-over-the-api) for the
take-over names it may ask for and `may_be_writing`.

## Retention and disk use

`keep` takes a `count`, an `age` or both. It only marks older snapshots
**expired**: Dill deletes no data, so prune old archives or ZFS snapshots
yourself. An expired snapshot may no longer be restorable. Safety copies are
counted on their own.

Each saved snapshot also keeps its image, tagged under
`localhost/dill-snapshot/`, so a large `count` on a service that updates often
uses real disk space. It is freed when the snapshot expires, or its save failed.
`down` and teardown keep these tags. For a stack that is gone for good, remove
them on its host:

```sh
printf %s STACKNAME | shasum -a 256 | cut -c1-16    # STACK below
docker images | grep localhost/dill-snapshot/STACK  # or podman images
docker rmi localhost/dill-snapshot/STACK/SERVICE:ID
```

To delete old data, let `save` do it once its own archive is written. With
`keep { count = 5 }`, this keeps the 20 newest archives:

```pkl
save = List("sh", "-c", "cd /backups && f=$DILL_SNAPSHOT_ID.tar && tar -cf $f.tmp -C /data . && sha256sum < $f.tmp > $f.sha256 && mv $f.tmp $f && { ls -1t *.tar | tail -n +21 | while read -r old; do rm -f -- $old $old.sha256; done; true; }")
```

Use one folder for each service, and keep well more than `count`: safety copies
are in there too. A saved snapshot whose archive is gone still looks restorable,
and its restore fails and leaves the service down.

## After a failure

**A save failed.** The update stops. When the host confirms the command has
stopped, the old container is started again. Fix the command and deploy again,
or, if there is nothing worth saving (the volume was deleted, say), use "Update
*service* without saving it".

**A command may still be running.** Brine says so. Check the host (a
`dill-snapshot-` container, or your script), stop it yourself if needed, then
confirm on the stack page.

**A restore failed or was interrupted.** The data is unknown and the service
stays down until you choose, each with its own review:

| Choice | What happens |
| --- | --- |
| Retry the restore | The same snapshot again |
| Restore the safety copy | The data from just before the restore |
| Use the data as it is | Runs on whatever is there, which may be half restored |
| The old data was deleted, start fresh | Runs on what the volume holds now, nothing saved first. Only if you deleted the data yourself |

The host remembers this under the stack's name, so deleting the stack or its
volume does not clear it. If the agent's state folder was lost, there is no
snapshot to offer: only the last two choices work.

## Going back to an older Brine

Once a save or a restore has run on a stack, a host on Dill v0.30.0, which Brine
v0.19.0 uses, **refuses to change that stack** until it is upgraded again. For
stacks on Brine's own machine, that means upgrading Brine again. Older versions
do not show snapshots; the saved data and image tags stay where they are.
