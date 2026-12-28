---
title: Move by hand
description: Copy a stack's volumes and folders to another host with your own commands, check each copy and deploy there.
---

Move a stack and its data yourself, when Brine [refuses to move it](/stacks/move/#what-brine-refuses). The app is down from step 3 until step 5.

You need an SSH login on the new host that runs the engine without `sudo`, such as `root`. Run the commands on the old host in a root shell. The examples move the stack `notes` with its volume `notes_db` to `192.168.1.10`. For a Podman host, write `podman` for that host.

## 1. Check while the app runs

1. [Add the new host](/hosts/add/) with deploy access.
2. Run `uname -m` on both hosts. If they differ, move databases [as dumps](#postgresql-as-a-dump).
3. List the containers, then the volumes and folders of each one:

```sh
docker ps -a --filter label=dill.stack=notes --format "{{.Names}}"
docker inspect -f "{{range .Mounts}}{{println .Type .Name .Source .Destination}}{{end}}" CONTAINER
```

4. Add any other volume your stack file lists under `volumes`. For each volume, note its labels and check that no other app uses it:

```sh
docker volume inspect -f "{{.Driver}} {{.Options}} {{.Labels}}" notes_db
docker ps -a --filter volume=notes_db --format "{{.Names}}"
```

The first must show `local` and no options. A volume with another driver, or with options, keeps its data somewhere else and these steps do not copy it.

5. On the new host, check that the space is free, the ports are free and no volume has the same name. Then download the copy tool on both hosts.

```sh
docker system df -v
ssh root@192.168.1.10 'df -h; ss -ltn; docker volume ls'
docker pull docker.io/library/debian:trixie-slim
ssh root@192.168.1.10 docker pull docker.io/library/debian:trixie-slim
```

## 2. Turn off what acts by itself

Note what you turn off, so that you can turn it on again:

- Git **Auto-deploy new commits**.
- The update rule: the stack's name, **Change** beside **Updates**, **Turn off**.
- Triggers and schedules, under **Settings → Webhooks**.
- The daily backup: note its job and time on the **Backups** tab, then **Remove**.

## 3. Take the app down

Press **Down** on the stack and apply. Do not use **Stop**: stopped containers can start again. This must now print nothing:

```sh
docker ps -a --filter label=dill.stack=notes --format "{{.Names}}"
```

## 4. Copy one volume at a time

Do all three parts for one volume, then start on the next.

**Create it** on the new host, with each label from step 1 as one `--label`:

```sh
ssh root@192.168.1.10 docker volume create --label dill.managed=true --label dill.stack=notes notes_db
```

:::caution
The volume on the new host must be new and empty. Docker does not tell you if it existed already, so if step 1 listed one with this name, stop.
:::

**Copy it:**

```sh
docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --numeric-owner --sparse --acls --xattrs "--xattrs-include=*" -C /data -cf - . | ssh root@192.168.1.10 docker run --rm -i --network none -v notes_db:/data docker.io/library/debian:trixie-slim tar --numeric-owner --acls --xattrs "'--xattrs-include=*'" -C /data -xpf -
```

**Check it.** The two commands must print the same hash:

```sh
docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "--xattrs-include=*" -C /data -cf - . | sha256sum
ssh root@192.168.1.10 docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "'--xattrs-include=*'" -C /data -cf - . | sha256sum
```

If they differ, or the copy printed an error, remove the volume **on the new host** with `ssh root@192.168.1.10 docker volume rm notes_db`, and do all three parts again.

### Folders

A folder copies the same way. Make it on the new host, check that `ls -A` shows nothing in it, and use its full path in place of `notes_db` in the copy and both checks.

| Folder | Where it is |
|---|---|
| `./data` on Brine's own host | `local-agent/stacks/notes/data` in Brine's data folder |
| `./data` on a paired host | `/var/lib/brine-agent/deploy/stacks/notes/data` |
| A full path, such as `/mnt/photos` | Use the same path on the new host: mount the same share, or copy it |

## 5. Deploy on the new host

1. Press the stack's name, **Change** beside **Target**, choose the host and press **Set target**.
2. If the new host has the other engine, change `engine` in the stack file. Set typed [secrets](/stacks/secrets/) again.
3. Press **Plan**. Tick **Use the existing data in these volumes** if it asks. That is your copy.
4. If a volume you copied is listed to be **created**, its name is wrong: press **Discard** and fix it.
5. Apply. Then open the app and check old and new data.

Turn on again what you turned off in step 2, and point your DNS or proxy at the new host. **Go back** and the copies under **Saved data** stay with the old host.

## PostgreSQL as a dump

A dump takes the place of copying the database's volume. Before **Down**, press **Stop** on the containers that write to the database, then dump it. Use your database's user and name:

```sh
docker exec notes_db pg_dump -U postgres -Fc app > app.dump
docker exec -i notes_db pg_restore -l < app.dump
```

The second command lists what the dump holds. After step 5, stop the writers on the new host, load the dump, start them and delete `app.dump`:

```sh
ssh root@192.168.1.10 docker exec -i notes_db pg_restore -U postgres --clean --if-exists --exit-on-error -d app < app.dump
```

## Rare cases

- A volume named with 64 hex digits is anonymous. Copy it into a new volume such as `notes_data`, and before **Plan** add `["data"] {}` to `volumes`, mounted at the same path.
- A rootless new host takes no secret files, no ports below 1024 unless it allows them, and only file owners in its own range.

## Delete the old copy

Once the app works on the new host and has a backup there, delete the old volumes with `docker volume rm notes_db`. This cannot be undone.

To return before that: **Down** on the new host, set the target back, **Plan** and apply. Everything written on the new host is then left behind.
