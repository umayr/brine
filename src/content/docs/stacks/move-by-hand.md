---
title: Move a stack by hand
description: Copy a stack's volumes and folders to another host with your own commands, check each copy and deploy there.
---

Copy a stack and its data yourself when [Brine refuses to](/stacks/move/#what-brine-refuses).

Run these on the old host in a root shell. You need SSH to the new host as `root`, or another user who needs no `sudo` for Docker.

The examples move stack `notes`, volume `notes_db`, to `192.168.1.10`. For a Podman host, write `podman` in its commands. The app is down from step 2 to step 4.

## 1. Check while the app runs

1. [Add the new host](/hosts/add/) with deploy access.
2. Run `uname -m` on both. If they differ, [move databases as dumps](#dump).
3. List the containers, then each one's volumes and folders:

   ```sh
   docker ps -a --filter label=dill.stack=notes --format "{{.Names}}"
   docker inspect -f "{{range .Mounts}}{{println .Type .Name .Source .Destination}}{{end}}" CONTAINER
   ```

4. Add any other volume under `volumes` in your stack file.
5. Check each volume, and note its labels:

   ```sh
   docker volume inspect -f "{{.Driver}} {{.Options}} {{.Labels}}" notes_db
   docker ps -a --filter volume=notes_db --format "{{.Names}}"
   ```

   Go on only with `local`, no options and no other app.

6. Check the new host's space, ports and volume names. Get the copy tool:

   ```sh
   docker system df -v
   ssh root@192.168.1.10 'df -h; ss -ltn; docker volume ls'
   docker pull docker.io/library/debian:trixie-slim
   ssh root@192.168.1.10 docker pull docker.io/library/debian:trixie-slim
   ```

## 2. Take the app down

1. Turn off, and note:
   - Git **Auto-deploy new commits**.
   - The update rule: the stack's name, **Change** beside **Updates**, **Turn off**.
   - Triggers and schedules, under **Settings → Webhooks**.
   - The backup schedule: note what and when, then **Remove** on the **Backups** tab.
2. Press **Down** on the stack and apply. Do not use **Stop**: stopped containers can start again.
3. Check that this prints nothing:

   ```sh
   docker ps -a --filter label=dill.stack=notes --format "{{.Names}}"
   ```

## 3. Copy the data

:::caution
Each new volume must be empty, and Docker does not say if it existed. Stop if step 1 listed its name.
:::

Do these steps for one volume, then the next.

1. Create it, with each label from step 1 as one `--label`:

   ```sh
   ssh root@192.168.1.10 docker volume create --label dill.managed=true --label dill.stack=notes notes_db
   ```

2. Copy it:

   ```sh
   docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --numeric-owner --sparse --acls --xattrs "--xattrs-include=*" -C /data -cf - . | ssh root@192.168.1.10 docker run --rm -i --network none -v notes_db:/data docker.io/library/debian:trixie-slim tar --numeric-owner --acls --xattrs "'--xattrs-include=*'" -C /data -xpf -
   ```

3. Check it. Both commands must print the same hash:

   ```sh
   docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "--xattrs-include=*" -C /data -cf - . | sha256sum
   ssh root@192.168.1.10 docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "'--xattrs-include=*'" -C /data -cf - . | sha256sum
   ```

On an error or different hashes, remove the volume **on the new host** and repeat:

```sh
ssh root@192.168.1.10 docker volume rm notes_db
```

Copy folders the same way, with the full path for `notes_db`. The new folder must be empty (`ls -A`).

| Folder | Where it is |
|---|---|
| `./data` on Brine's own host | `local-agent/stacks/notes/data` in Brine's data folder |
| `./data` on a paired host | `/var/lib/brine-agent/deploy/stacks/notes/data` |
| `/mnt/photos` or another full path | Same path on the new host: mount the share, or copy it |

## 4. Deploy on the new host

1. Press the stack's name, **Change** beside **Target**, choose the host and press **Set target**.
2. If the new host has the other engine, change `engine` in the stack file. Set typed [secrets](/stacks/secrets/) again.
3. Press **Plan**. Tick **Use the existing data in these volumes** if asked.
4. If a copied volume shows as **created**, press **Discard** and fix its name.
5. Apply, and check old and new data in the app.
6. Turn on what you turned off, and move your DNS or proxy.

**Go back** and the copies under **Saved data** stay with the old host.

## 5. Delete the old copy

To return instead: **Down**, set the target back, **Plan** and apply. What the new host wrote is left behind.

Delete old volumes only once the app works and has a backup on the new host. This cannot be undone.

```sh
docker volume rm notes_db
```

<details>
<summary id="dump">Move PostgreSQL as a dump</summary>

A dump takes the place of copying the database's volume. Before **Down**, press **Stop** on the containers that write to the database. Then dump it, with your database's user and name:

```sh
docker exec notes_db pg_dump -U postgres -Fc app > app.dump
docker exec -i notes_db pg_restore -l < app.dump
```

The second command lists what the dump holds. After step 4, stop the writers on the new host and load the dump:

```sh
ssh root@192.168.1.10 docker exec -i notes_db pg_restore -U postgres --clean --if-exists --exit-on-error -d app < app.dump
```

Start the writers and delete `app.dump`.

</details>

<details>
<summary>If a volume has a long hex name, or the new host is rootless</summary>

A volume named with 64 hex digits is anonymous. Copy it into a new volume such as `notes_data`. Before **Plan**, add `["data"] {}` to `volumes`, mounted at the same path.

A rootless host takes no secret files. It takes ports below 1024 only if it allows them, and only file owners in its own range.

</details>
