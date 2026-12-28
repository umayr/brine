---
title: Save data before updates
description: Save a service's data before an update changes its image, and put it back if the update goes wrong.
---

Have a copy of an app's data taken before each update, and put it back when you need to.

You write the save and restore commands in the recipe, and Brine runs them in a container. This is not a backup: the copy goes where your command puts it, often the same disk. To send it elsewhere, use [restic or rclone](/backups/offsite/).

## Add it to a service

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
services {
  ["app"] {
    image = "docker.io/library/nginx:1.29"
    mounts { ["/data"] { volume = "data" } }
    snapshot {
      image = "docker.io/library/alpine:3.22"
      save { "sh"; "-c"; "cd /backups && f=$DILL_SNAPSHOT_ID.tar && tar -cf $f.tmp -C /data . && sha256sum < $f.tmp > $f.sha256 && mv $f.tmp $f" }
      restore { "sh"; "-c"; "cd /backups && f=$DILL_SNAPSHOT_ID.tar && sha256sum < $f | cmp -s - $f.sha256 && find /data -mindepth 1 -delete && tar -xf $f -C /data" }
      mounts {
        ["/data"] { volume = "data" }
        ["/backups"] { volume = "backups" }
      }
      keep { count = 5 }
    }
  }
}
volumes { ["data"] {}; ["backups"] {} }
```

Keep the checksum, so that a damaged copy never replaces your data. The service stops while the command runs. For a database dump, set `saveWhile = "running"`. Without `restore` you can save but not restore.

## When it runs

Before a deploy or update that replaces the service with another image. The plan lists each save and how long the service may be down. **Update … without saving it** skips it once. A failed save stops the update. Nothing is saved on a schedule.

## Restore data

**Restore data** puts an app's data back. It is not [**Restore**](/stacks/file-versions/), which brings back files.

On **History**, find the copy under **Saved data** and press **Restore data** (owner only). Type the stack's name and apply.

![The review of restoring a service's saved data](shot:restore-data)

:::danger
It replaces the data with the saved copy. Everything written after the copy was made is lost.
:::

This is a deploy of the whole stack, from the files of the last deploy that succeeded. Brine then:

1. Keeps a safety copy of the current data.
2. Stops the service and the services that depend on it.
3. Runs your `restore` and starts this service on the saved image.

Only what your `restore` writes is put back. The image must still be on the host. The next normal deploy updates the image again, so use [**Go back**](/stacks/going-back/) if you must stay on the old one.

## If a restore fails

The service stays down until you choose, after **Unblock** if the request is unknown. Stop any `dill-snapshot-` container first.

| Choice | Result |
|---|---|
| Retry the restore | The same copy again |
| Restore copy | The data from just before |
| Keep data | Runs on what is there, maybe half restored |
| Start fresh | Only after you deleted the data yourself |

## Old copies

`keep` takes `count`, `age` or both and marks older copies **expired**. Their data stays unless the block has a `remove` command:

```pkl
remove { "sh"; "-c"; "cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && rm -f \"$f\" \"$f.sha256\"" }
```

:::caution
This deletes saved data for good, after a successful deploy, and automatic deploys do it without asking. Keep the quotes and `:?`, so that a missing ID deletes nothing.
:::

To keep them in a manual deploy, untick **Delete expired snapshots after this succeeds**. The command must succeed only when nothing of that ID is left. It cannot delete from the service's own volumes, so keep copies elsewhere, with a [storage marker](/stacks/keep-running/) on a share.

The newest copy and copies a restore may need are never deleted. Each copy keeps its image on the host, so a large `count` uses disk. If a removal fails, the deploy still succeeds and **History** names the copy.

Down and Teardown keep those images too. For a stack that is gone for good, remove them on the host (`podman` works the same):

```sh
printf %s notes | shasum -a 256 | cut -c1-16        # STACK below
docker images | grep localhost/dill-snapshot/STACK
docker rmi localhost/dill-snapshot/STACK/SERVICE:ID
```
