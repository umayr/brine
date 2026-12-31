---
title: Save data before updates
description: Save a service's data before updates or on a schedule, and put it back.
---

Have Brine copy an app's data before updates and on a schedule.

The copy goes where your command puts it, often the same disk. To send it elsewhere, use [restic or rclone](/backups/offsite/).

## Add it to a service

1. Add a `snapshot` block with your own `save` and `restore` commands:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   name = "notes"
   services {
     ["app"] {
       image = "docker.io/library/nginx:1.29"
       healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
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

2. Deploy.

Keep the checksum, so that a damaged copy never replaces your data. For a database dump, set `saveWhile = "running"`. Without `restore` you can save but not restore.

Save and restore join the stack's network and the service's networks. Podman older than 5 joins only the stack's network.

Brine saves before a deploy or update that changes the service's image. The service stops while it saves. A failed save stops the update.

The plan lists each save and how long the service may be down. **Update … without saving it** skips the save once.

## Save every night

Add `schedule { at = "03:30" }` to the block and deploy. [Other times](/stacks/scheduled-jobs/#add-the-schedule) work as for a job.

## Restore data

:::danger
This replaces the data with the saved copy. Everything written after the copy was made is lost.
:::

**Restore data** puts back an app's data. [**Restore**](/stacks/file-versions/) is different: it brings back files.

1. Open **History** and find the copy under **Saved data**.
2. Press **Restore data** (owner only).
3. Type the stack's name and apply.

![The review of restoring a service's saved data](shot:restore-data)

It deploys the whole stack from the files of the last successful deploy, with this service on the saved image. That image must still be on the host. The next normal deploy updates it again: use [**Go back**](/stacks/going-back/) to stay.

## Delete old copies

`keep` marks older copies **expired**. Their data stays unless you add a `remove` command:

:::caution
This deletes saved data for good, and automatic deploys and scheduled backups do it without asking. Keep the quotes and `:?`, so that a missing ID deletes nothing.
:::

```pkl
remove { "sh"; "-c"; "cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && rm -f \"$f\" \"$f.sha256\"" }
```

It runs after a successful deploy or scheduled backup. To keep the copies in a manual deploy, untick **Delete expired snapshots after this succeeds**.

<details>
<summary>If a restore fails</summary>

The service stays down until you choose. If the request is unknown, press **Unblock** first. Stop any `dill-snapshot-` container first.

| Choice | Result |
|---|---|
| Retry the restore | The same copy again |
| Restore copy | The data from just before |
| Keep data | Runs on what is there, maybe half restored |
| Start fresh | Only after you deleted the data yourself |

A restore first keeps a safety copy of the current data. It stops the service and those that depend on it. Only what your `restore` writes is put back.

</details>

<details>
<summary>Write your own <code>remove</code> command</summary>

- `keep` takes `count`, `age` or both.
- The command must succeed only when nothing of that ID is left.
- It cannot delete from the service's own volumes. Keep copies elsewhere, such as a share with a [storage marker](/stacks/keep-running/).
- The newest copy and copies a restore may need are never deleted.
- If a removal fails, the deploy still succeeds and **History** names the copy.

</details>

<details>
<summary>If saved images fill the disk</summary>

Each copy keeps its image on the host, even after Down and Teardown. For a stack that is gone for good, remove them on the host (`podman` works the same):

```sh
printf %s notes | sha256sum | cut -c1-16        # STACK below
docker images | grep localhost/dill-snapshot/STACK
docker rmi localhost/dill-snapshot/STACK/SERVICE:ID
```

</details>
