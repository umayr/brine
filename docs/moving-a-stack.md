# Move a stack to another host

Changing a stack's target moves its recipe, files, variables and secret bindings,
**not its data**. Brine can move a stack [with its volumes and
folders](#with-brine). What it refuses, you can move [by hand](#by-hand).

## With Brine

Press the stack's name, then **Change** beside **Target**, and **Move with its
data**, in an owner's browser session. Both hosts need deploy access.

1. Choose the host and press **Review**. Brine lists what would be copied, with
   sizes, what stays behind, roughly how long the app is down, and everything that
   stands against the move. This changes nothing.
2. Type the stack's name and press **Move**. Brine asks both hosts
   again, takes the app down, locks the stack on both, copies each volume and
   data folder, compares every copy, and changes the target.
3. **Plan** and apply on the new host. The app does not start there by itself.
   Then check the app, and do what the page lists: point DNS or your proxy at the
   new host, and save again the triggers, schedules, update rule and backup that
   were for the old one. The move turns Git auto-deploy off.

The stack's address changes to the new host's, and its history goes with it. A
move to a host that has a stack of the name is refused at **Review**. While it
runs, no other stack can take the name on either host, and **Return to the old
copy** needs the name free on the old one.

The page of the move shows each step, what has been copied, and what went wrong.
Anyone who may read the stack can open it. You can close it: the move goes on, also
after Brine restarts.

- **While it runs, nothing else is done with the stack**: deploys, updates,
  triggers, schedules, backups, runs, Git auto-deploy, a change of target, delete
  and accepting an agent's draft are refused with `stack_moving`. You can still
  edit its files.
- A host takes part in one move at a time. Another waits, and says for what.
- When a host is away or busy, Brine tries again by itself, at most every 30
  seconds.
- When it cannot know what to do, such as a down without a final answer or a copy
  that differs, the move **waits for you**: the stack's page, the list, Needs
  attention and an [alert](alerts.md) say so. **Continue** tries that step again.
- **Cancel move** works until the target changes. The stack stays on the old host,
  the copies on the new one are deleted, and the app is **not** started again:
  press **Plan** on the old host. If the new host cannot be asked, Brine waits for
  it, or you cancel without it by typing the stack's name, once you have made sure
  that the app does not run there.

**The old data stays.** Brine never deletes it; the page shows what to delete by
hand, and the old host does not start the stack meanwhile
([how](hosts.md#a-stack-that-moves-with-its-data)). **Move back**
takes the app down on the new host and sets the target back. The old host has the
data as it was at the move: **what was written since is lost to it**, and stays on
the new host.

A new stack of the same name on the old host does not start there either, and can
change or delete nothing: the old data is kept under that name. Only **End the
unfinished move**, offered when such a stack reviews a move, hands it the data,
and says so first. Delete or copy the data before that, or choose another name.

Brine refuses, before anything is changed:

- hosts of another engine kind (Docker and Podman) or CPU type, one that is not
  connected or has no deploy access;
- a stack that [needs a second person](deploying.md#needs-a-second-person), has a
  request without a final answer, or has an [agent's source](security.md#agents)
  nobody applied;
- one that runs Brine or an agent itself, or that Brine did not deploy;
- anonymous volumes, volumes with a driver or options, volumes another app uses,
  device files, and data with another file system mounted inside it;
- a volume or folder that the recipe does not use on the new host
  (`recipe_differs`). That is so for a full path to a folder in the stack's own
  folder, when the new host keeps stacks elsewhere: write it relative to the
  stack's folder, such as `./data`, deploy that on the old host and review again;
- a new host that already has the stack, a volume or a data folder of it, or too
  little space, or, if rootless, too few file owners.

If a host still has the mark of a move that Brine no longer knows, for example
after restoring a backup, a review to that host shows **End the unfinished move**.
If Brine cannot read its own record of a move, it does nothing with that stack.
Look at both hosts first; then stop Brine and remove
`<data-dir>/moves/ID.json`, where `ID` is the name of the stack's folder in
`<data-dir>/stacks`: the one whose `meta.json` has the stack's name.

## By hand

This moves a stack from host **A** to host **B**. The app is down from step 4 to
step 6.

Run the commands on A, in a root shell, unless a step says otherwise. Replace the
words in capitals:

| Name | Is |
|---|---|
| `STACK`, `CONTAINER` | the stack, and one of its containers |
| `VOLUME`, `IMAGE` | a volume and an image it uses |
| `FOLDER`, `NEWFOLDER` | a data folder's full path on A, and on B |
| `USER@HOSTB` | an SSH login on B that runs the engine without `sudo`: `root`, or the rootless Podman user |

The commands say `docker`. Where a host runs Podman, write `podman` for that
host: in a command with `ssh`, the word after `USER@HOSTB` is B's. `IMAGE` in
step 1 and the long `debian` name (it has GNU tar) are written in full, as Podman
needs.

## 1. Check, while the app runs

Pair B first, with [deploy access](hosts.md#add-a-host). Fix everything here
before you stop anything.

**CPU.** Both must print the same. If not, do not copy a database's volume: move
it as a [dump](#databases).

```sh
uname -m
ssh USER@HOSTB uname -m
```

**What the stack uses.** List its containers, then each one's volumes and folders:

```sh
docker ps -a --filter label=dill.stack=STACK --format "{{.Names}}"
docker inspect -f "{{range .Mounts}}{{println .Type .Name .Source .Destination}}{{end}}" CONTAINER
```

Write them all down, with the recipe's `volumes` (jobs may use more).

- A volume named with 64 hex digits is [anonymous](#anonymous-volumes).
- A folder under `stacks/STACK/` is the stack's own (`./data` in the recipe).
  Copy it if the app writes there. Files that came with the stack are sent by
  Brine.
- Any other folder (`/mnt/...`) must be on B under the same path: mount the same
  share there, or copy it like a data folder.

**Who else uses them.** For each volume, then for all folders:

```sh
docker ps -a --filter volume=VOLUME --format "{{.Names}}"
docker inspect -f "{{.Name}}{{range .Mounts}} {{.Source}}{{end}}" $(docker ps -aq)
```

If another app writes to one, moving it leaves that app behind with the old data.

**Volume settings.** This should show `local` and no options (`map[]` or `null`),
followed by the labels, which you need in step 5. Other drivers and options (NFS,
CIFS) are not covered: the data is not on A.

```sh
docker volume inspect -f "{{.Driver}} {{.Options}} {{.Labels}}" VOLUME
```

**Space.** Compare the sizes with what is free on B's disk that holds volumes:

```sh
docker system df -v
du -sh FOLDER
ssh USER@HOSTB df -h
```

**Names and ports on B.** No volume of yours may be listed, no container of this
stack, and the ports you publish must be free.

```sh
ssh USER@HOSTB docker volume ls
ssh USER@HOSTB docker ps -a
ssh USER@HOSTB ss -ltn
```

**Images.** Pull the copy tool on both hosts, and each of the app's images on B:

```sh
docker pull docker.io/library/debian:trixie-slim
ssh USER@HOSTB docker pull docker.io/library/debian:trixie-slim
ssh USER@HOSTB docker pull IMAGE
```

A private image needs its [saved login](deploying.md#private-registries) ticked
for B. An image built on A goes over with
`docker save IMAGE | ssh USER@HOSTB docker load`.

**The recipe and B.**

- `engine` must be B's engine. Change it in step 6 if not; Podman also
  needs full image names (`docker.io/library/...`).
- A rootless B takes no [managed secrets](secrets.md), and no ports below 1024
  unless the host allows them.
- A rootless B also has a highest file owner. Run this for every volume and
  folder (use `FOLDER` in place of `VOLUME`). The first command's number must be
  smaller than the last column of the second added up (usually 65537):

  ```sh
  docker run --rm --network none -v VOLUME:/data:ro docker.io/library/debian:trixie-slim find /data -printf "%U\n%G\n" | sort -n | tail -n 1
  ssh USER@HOSTB podman unshare cat /proc/self/uid_map
  ```

- A [macvlan or fixed address](../dill/docs/networks.md#give-a-container-its-own-address-at-home)
  needs the same network and interface on B, with the address free.
- On an SELinux host, add `--security-opt label=disable` to each `docker run`
  below (not tried).

## 2. Turn off what acts by itself

Otherwise the app can be started or deployed in the middle of the move. Note what
you turn off:

- **Git settings → Auto-deploy new commits**, then **Save settings** (Git stacks).
- The stack's name, **Change** beside **Updates**: **Turn off**.
- **Settings → Webhooks**: disable the stack's triggers and schedules.
- **Backups**: note the job and time, then **Remove**.

## 3. Large data: copy most of it first (optional)

`rsync` can copy while the app runs, so that after **Down** it takes only the
changes. It needs `rsync` on both hosts and a rootful A.

**The first pass alone is not a usable copy**: files change while they are read,
and a database copied this way may not start.

Create the volume on B (step 5), then find both paths:

```sh
docker volume inspect -f "{{.Mountpoint}}" VOLUME
ssh USER@HOSTB docker volume inspect VOLUME
```

Copy between the two paths you found (Docker's are shown), keeping the `/` at
the end of both. For a folder, use `FOLDER/` and `NEWFOLDER/`.

```sh
rsync -aHAXS --numeric-ids --delete /var/lib/docker/volumes/VOLUME/_data/ USER@HOSTB:/var/lib/docker/volumes/VOLUME/_data/
```

For a rootless B, use its path (the `Mountpoint` above) and add
`--rsync-path="podman unshare rsync"`:

```sh
rsync -aHAXS --numeric-ids --delete --rsync-path="podman unshare rsync" /var/lib/docker/volumes/VOLUME/_data/ USER@HOSTB:/home/USER/.local/share/containers/storage/volumes/VOLUME/_data/
```

## 4. Down

On the stack page press **Down**, read the review and apply it. It removes the
containers and keeps the volumes and folders.

Not **Stop**: stopped containers can start again, for example after a reboot, and
Brine refuses to change the target while they exist.

This must print nothing:

```sh
docker ps -a --filter label=dill.stack=STACK --format "{{.Names}}"
```

## 5. Copy and check

For each volume, create it on B with every label step 1 showed, one `--label`
each. Usually these two; a volume from Compose may have none that matter. Dill
refuses a volume whose `dill.` labels differ from the recipe's.

Docker says nothing when the volume exists already. If step 1 showed one of this
name on B, stop: do not copy into it or remove it until you know whose it is.

```sh
ssh USER@HOSTB docker volume create --label dill.managed=true --label dill.stack=STACK VOLUME
```

Copy it. The volume on B must be new and empty. (After step 3, do not create it
again: run the same `rsync` once more, then the check. Only then is it a copy.)

```sh
docker run --rm --network none -v VOLUME:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --numeric-owner --sparse --acls --xattrs "--xattrs-include=*" -C /data -cf - . | ssh USER@HOSTB docker run --rm -i --network none -v VOLUME:/data docker.io/library/debian:trixie-slim tar --numeric-owner --acls --xattrs "'--xattrs-include=*'" -C /data -xpf -
```

**Check it.** Both commands must print the same hash:

```sh
docker run --rm --network none -v VOLUME:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "--xattrs-include=*" -C /data -cf - . | sha256sum
ssh USER@HOSTB docker run --rm --network none -v VOLUME:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "'--xattrs-include=*'" -C /data -cf - . | sha256sum
```

If they differ, or the copy printed an error, do not go on. Remove the volume **on
B** (`ssh USER@HOSTB docker volume rm VOLUME`), create it and copy again.

**Folders** go the same way. Make each one on B, empty:

```sh
ssh USER@HOSTB mkdir -p NEWFOLDER
ssh USER@HOSTB ls -A NEWFOLDER
```

Then run the copy and the two checks with `-v FOLDER:/data:ro` on A and
`-v NEWFOLDER:/data` (`:ro` for the check) on B. A stack's own folder is under:

| Host | Path |
|---|---|
| Brine's own | `DATA-DIR/local-agent/stacks/STACK/` |
| Paired | `/var/lib/brine-agent/deploy/stacks/STACK/` |
| Paired, rootless | `/home/USER/brine-agent/deploy/stacks/STACK/` |

### Databases

A database's own dump is the safest copy, and the only one that works between CPU
types. Use it **instead of** copying that volume. For PostgreSQL, with the
database service `db`, user `postgres` and database `DATABASE`:

1. Before **Down**, stop the services that write to it (**Stop** on their
   containers), then:

   ```sh
   docker exec STACK_db pg_dump -U postgres -Fc DATABASE > app.dump
   docker exec -i STACK_db pg_restore -l < app.dump
   ```

   The second command lists what the dump holds. Other databases and roles are
   not in it.
2. After step 6, stop those services on B the same way, load the dump, and start
   them:

   ```sh
   ssh USER@HOSTB docker exec -i STACK_db pg_restore -U postgres --clean --if-exists --exit-on-error -d DATABASE < app.dump
   ```

Other databases have their own tools, such as `mariadb-dump`. `app.dump` holds
your data: delete it at the end.

### Anonymous volumes

**Down** leaves them on A but the new containers start with empty ones. Copy each
into a volume of a new name on B, such as `STACK_data` (write that name after
`ssh` in step 5's commands), and before **Plan** add it to the recipe: `["data"]
{}` under `volumes`, mounted at the path step 1 showed.

## 6. Change the target and deploy

1. Open the stack, press its name, **Change** beside **Target**, pick B, **Set
   target**. Nothing is moved or removed.
2. If B's engine differs, change `engine` in the recipe. Values you typed for
   secrets must be set again on **Variables**.
3. Press **Plan** and read it. A review may list the volumes you copied and ask
   you to tick **Use the existing data in these volumes** (or, for a volume
   without labels, say the new stack will use it). That is your copy. If a volume
   you copied is listed to be **created**, its name is wrong: **Discard** and fix
   it.
4. Apply. Then check the app itself: sign in, open old and new items, write
   something.

## 7. Save again what was tied to A

- Turn Git auto-deploy and the update rule back on.
- Make new triggers and schedules: those for A are refused.
- Save the backup schedule again and press **Backup**.
- Point DNS, your proxy or your router at B.

Saved snapshots, **Go back** to earlier deploys and A's
[secret files](secrets.md#removing-files) stay with A.

## Nothing stops A from starting the old app

A still has the volumes and folders. Setting the target back, running `dill up`
there by hand, the old Compose or Portainer stack, or a Brine restored from an
older backup can start the app on them again, and then two copies run with
different data. So until the old data is gone:

- do not set the target back to A except to go back;
- remove the old Compose or Portainer stack, **keeping its volumes**;
- delete the old data once you trust B.

## Go back

- **Before the first Apply on B:** set the target to A, **Plan**, Apply.
- **After it:** **Down** on B, set the target to A, **Plan**, Apply. A has the
  data as it was: **everything written on B is lost.**
- **To keep what B wrote:** move it back with this guide. A's old volumes and
  folders must be removed first, as step 5 copies only into new, empty ones. Save
  a backup of B's data somewhere else before that: B then holds the only copy.

## Delete the old copy

Only after you have checked the app on B, best after some days and a backup there.
These run **on A**, one for each volume and folder, and cannot be undone. Read
the name before each.

```sh
docker volume rm VOLUME
rm -r FOLDER
rm app.dump
```
