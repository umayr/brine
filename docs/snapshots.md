# Snapshots and restore

A service with a `snapshot` block has its data saved before an update replaces
it, and can have it put back. You write the save and restore commands; Dill runs
them in a container. It works on Brine's own host and on paired hosts whose agent
reports it.

**A snapshot is not a backup.** Data goes where your command puts it, often the
same disk. To send it to another machine, use the
[restic and rclone blocks](offsite-backups.md). See also
[known limits](known-limits.md).

## The recipe

```pkl
amends "package://pkg.ushd.ca/dill@0.37.0#/dill.pkl"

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

- The service is stopped while the command runs; `saveWhile = "running"` keeps it
  running, as a database dump needs.
- Without `restore` the service is saved but cannot be restored.
- Commands get `DILL_SNAPSHOT_ID`, `DILL_SNAPSHOT_OPERATION`,
  `DILL_SNAPSHOT_STACK` and `DILL_SNAPSHOT_SERVICE`, and join the stack network.
  Exit 0 means success.
- Keep the checksum. `tar -tf` misses some truncations, so a restore could delete
  the data and bring back only part. An archive without its `.sha256` is not
  restored. Delete leftover `.tmp` files after a failed save.

## When data is saved

Before a deploy or update replaces the service on a different image. A change
that keeps the image, such as to a port, saves nothing. The review lists each save, how long the service may be stopped, and
why one is not needed. **Update <service> without saving it** skips one for that
request only. Nothing is saved on a schedule
(see [scheduled backups](stack-backups.md)), and `dill` run by hand saves
nothing.

A failed save stops the update. The service is started again only when the host
confirms the command has stopped.

## Restore

**History** lists stored snapshots: service, time, image, state and safety
copies. **Restore data** opens a review; type the stack's name. It:

1. deploys the whole stack from the files of the last successful deploy, with
   this service on the snapshot's image;
2. saves a **safety copy** of the current data;
3. stops the service and its dependents, and runs `restore`.

**It brings back** what your command writes, and that image. **Everything written
after the snapshot is lost.** Other volumes, other services, variables, secrets
and your files are not restored. No trigger, Git deploy, retry or failed update
ever restores. It can pause Git auto-deploy; deploy triggers are not paused. It
has its own time limit (`timeout` in the block, else six hours).

- The next plain deploy or update runs the **current** image on the restored data
  (saving first). To stay on the old image use
  [Go back to this version](going-back.md#go-back-to-this-version), which by
  itself restores no data.
- A snapshot needs its image on the host. Without it there is no restore.
- With no successful deploy on record (say the stack was deleted and remade), the
  current source is deployed instead, and the review says so.
- The host files snapshots by stack name, so those of an earlier stack of the
  name, or unknown to Brine, are listed and need an extra confirmation.

### If a restore fails

The data is **unknown** and the service stays down until you choose, each with a
review:

| Choice | Result |
|---|---|
| Retry the restore | The same snapshot again |
| Restore the safety copy | The data from just before |
| Use the data as it is | Runs on whatever is there, maybe half restored |
| The old data was deleted, start fresh | Runs on what the volume holds now; nothing saved first. Only if you deleted the data yourself. Not offered once the service may have written |

Acknowledge an unknown request first, after checking the host. A
`dill-snapshot-` container may still be writing: stop it, then confirm. The host
keeps this state by stack name, so deleting the stack or volume does not clear
it. If the agent's state folder was lost there is no snapshot to offer, and only
the last two choices work.

## Retention and disk use

`keep` takes `count`, `age` or both, and marks older snapshots **expired**. Their
data stays unless you add a remove command; an expired one may no longer restore.
Safety copies are counted separately. Each snapshot also keeps its image under
`localhost/dill-snapshot/` until it expires or its save fails, so large counts
use disk. `down` and teardown keep these tags. For a stack gone for good:

```sh
printf %s STACKNAME | shasum -a 256 | cut -c1-16    # STACK below
docker images | grep localhost/dill-snapshot/STACK  # or podman images
docker rmi localhost/dill-snapshot/STACK/SERVICE:ID
```

## Deleting expired snapshots

**This deletes saved data and cannot be undone.** Nothing is deleted without a
`remove` command:

```pkl
remove = List("sh", "-c", "cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && rm -f \"$f\" \"$f.sha256\"")
```

- Keep the quotes and `:?`: without an ID the command fails instead of deleting.
- It must exit 0 only when nothing of that ID is left (also if already gone) and
  touch no other ID.
- The service's own volumes are read-only to it, so keep copies elsewhere. On a
  share, add a [storage marker](stack-files.md#storage-markers), or an unmounted
  share looks like "already gone".
- Needs `dill@0.32.0`+ in `amends` and an agent v0.32.0+; an older one refuses
  the recipe.

**When:** after a successful deploy or update, at most 10 at a time; never after
a failed or rolled-back one, a restore or Go back. The review lists them: untick
**Delete expired snapshots after this succeeds** to keep them. **Automatic
deploys and updates delete without review.** The API needs `"remove_snapshots": true`.

**Never deleted:** the newest saved snapshot, one a restore may need, and any
saved before v0.32.0 or with other mounts or environment than the recipe has now
(delete those yourself). Dill cannot see a path written only in the command, so
do not change it there.

**Failures** leave the deploy successful; History and Attention name the
snapshot.

| State | Meaning |
|---|---|
| `remove_failed` | May be partly deleted; a later deploy retries |
| `remove_unknown` | May be deleted or not, and the command may still run. The next deploy that saves, restores or removes for the service stops the leftover first, or is declined (`snapshot_failed`): stop the `dill-snapshot-` container yourself. Nothing to acknowledge |

Once removal starts, the snapshot cannot be restored. If the block's mounts or
environment change, a failed removal is not retried: delete the data yourself.
If the agent stopped mid-way, the deploy's outcome is **unknown** and the stack
takes no request until you acknowledge it.
