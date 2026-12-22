# Snapshots and restore

A service with a `snapshot` block has its data saved before an update replaces
it, and can have it put back. You write the command that saves and the one that
restores; Dill runs them and records what happened, and Brine shows it. It works
on the machine Brine runs on and on paired hosts whose agent reports it.

A snapshot is not a backup of your stack. The data goes wherever your command
puts it, which is often the same disk.

## A command in a container

```pkl
amends "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl"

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

The script gets `BRINE_OPERATION` (`save`, `restore` or `remove`) and
`BRINE_SNAPSHOT_ID`. A script marked `starts_services` cannot restore or remove.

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

`keep` takes a `count`, an `age` or both. It marks older snapshots **expired**.
Their data stays where it is unless the recipe says how to
[delete it](#deleting-expired-snapshots). An expired snapshot may no longer be
restorable. Safety copies are counted on their own.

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

## Deleting expired snapshots

**This deletes saved data and cannot be undone.** Nothing is deleted unless the
recipe has a `remove` command. For the example above, add to the `snapshot`
block:

```pkl
remove = List("sh", "-c", "cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && rm -f \"$f\" \"$f.sha256\"")
```

It deletes the archive and its checksum. Keep the quotes and the `:?`: without
an ID the command then fails instead of deleting. It needs `dill@0.32.0` or
later on the recipe's first line and an agent on v0.32.0 or later; an older agent
refuses the whole recipe, and Brine says to update it. For a
[command on the host](#a-command-on-the-host), write `remove = true` in the
`HostSnapshot` instead, and allow it in the
[host helper](host-helper.md#removing-saved-data), v0.32.0 or later.

The command must:

- exit 0 only when nothing of that ID is left, also when it was already gone;
- touch no other ID.

The service's own volumes and folders are read-only to it, so keep the copies
elsewhere. If they are on storage that has to be mounted, put a
[storage marker](hosts.md#storage-markers) on that mount. Without one, an
unmounted share looks like copies that are already gone.

**When it runs.** After a deploy or update has succeeded, for expired snapshots
only, at most 10 at a time. One that failed or was rolled back deletes nothing.

- **On the page**, the review lists each snapshot it deletes, how many wait for a
  later deploy, and why others are left alone. Untick **Delete expired snapshots
  after this succeeds** to delete none.
- **Automatic deploys** (Git auto-deploy, triggers and schedules) delete them
  too, without a review.
- **Over the API**, only with `"remove_snapshots": true`.
- A restore, "Go back" and every other action delete nothing.

**What is never deleted.** The newest saved snapshot, one that a restore may
need, and any that was saved by v0.31.0 or with other mounts or environment than
the recipe has now. Those stay expired; delete their data yourself. Dill cannot
see a path that is written only in the command, so don't change it there.

**If it fails**, the deploy still counts as succeeded. History and Attention name
the snapshot:

| State | Meaning |
| --- | --- |
| `remove_failed` | It may be partly deleted. A later deploy tries again |
| `remove_unknown` | It may be deleted or not, and the command may still be running. The next deploy that saves, restores or removes for that service first stops the leftover, and goes no further if it cannot. There is nothing to acknowledge |

If the agent itself was stopped in the middle, the deploy's own outcome is
unknown too, and the stack takes no other request, not even Restart, until you
check the host and acknowledge that deploy in History. That does not settle the
removal.

Once a removal has started, that snapshot can't be restored, whatever came of it.

A failed one is not tried again if the block's mounts or environment changed
since it was saved. Delete its data yourself. Attention shows it until a deploy
from the page without the `remove` command has succeeded; then you can add the
command again.

**If an unknown removal holds back a save or restore**, the review says so with
an unknown `snapshot.ready` check, and the deploy is declined (`snapshot_failed`)
before anything changes unless the host can show that the command has ended. See
on the host that it has: a `dill-snapshot-` container, or the host command that is
named. Then deploy again. If the host names a marker volume, remove it, but only
once the command has ended. Start, Restart and "Update *service* without saving
it" are not held back.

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
