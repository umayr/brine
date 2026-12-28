---
title: Move to another host
description: Move a stack with its volumes and folders to another host, with Brine or by hand.
---

Move an app and its data to another host. The app is down while it moves.

:::caution
The old host keeps the data. Once both copies exist, starting the old one again gives you two apps with different data.
:::

## Move with Brine

Both hosts need [deploy access](/hosts/add/).

1. Press the stack's name, **Change** beside **Target**, then **Move with its data**.
2. Choose the host and press **Review**. Brine lists what it will copy with sizes, how long the app is down and anything that blocks the move. Nothing changes.
3. Type the stack's name and press **Move**. Brine takes the app down, copies and compares each volume and folder, then changes the target.
4. **Plan** and apply on the new host. The app does not start by itself. Check it.
5. Point DNS or your proxy at the new host. Save again the triggers, schedules, update rule and backup, and turn Git auto-deploy back on.

![The review of moving a stack to another host](shot:move)

While it moves, nothing else can be done with the stack, though you can edit its files. You can close the page. If Brine cannot tell what happened, the move waits for you: press **Continue**. **Cancel move** works until the target changes, deletes the copies and does not start the app.

**Move back** takes the app down on the new host and returns to the old one. **Everything written on the new host since the move is lost to the old copy.** It stays on the new host.

Brine never deletes the old data. The page lists what to delete by hand once you trust the new host. Until then, a new stack of the same name cannot start on the old host.

## What Brine refuses

- Hosts with another engine (Docker and Podman) or CPU type.
- A stack that needs a second person, has an unfinished request, or that Brine did not deploy.
- One that runs Brine or an agent.
- Anonymous volumes, volumes with a driver or options, volumes another app uses, device files and mounts inside data.
- A new host that already has the stack or its volumes, or has too little space.
- A full path to the stack's own folder. Write it as `./data`, deploy and review again.

A review that shows **End the unfinished move** means a host still has the mark of a move Brine no longer knows, such as after a restore. Go on only if the stack does not run elsewhere.

## Move by hand

Use this when Brine refuses. First check that both hosts have the same CPU type (`uname -m`). Otherwise move databases as dumps. Note each volume and folder:

```sh
docker ps -a --filter label=dill.stack=notes --format "{{.Names}}"
docker inspect -f "{{range .Mounts}}{{println .Type .Name .Source .Destination}}{{end}}" CONTAINER
docker volume inspect -f "{{.Driver}} {{.Options}} {{.Labels}}" VOLUME
```

Write `podman` for a Podman host. A volume with another driver or options has its data elsewhere. Check that no other app uses these volumes, that the new host has the space, free ports and images, and no volume of the same name.

1. Turn off Git auto-deploy, the update rule, triggers, schedules and the backup.
2. Press **Down** on the stack and apply. Do not use **Stop**.
3. For each volume, create it on the new host with the labels shown above, then copy and compare. The two hashes must match.

```sh
ssh root@192.168.1.10 docker volume create --label dill.managed=true --label dill.stack=notes notes_db
docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --numeric-owner --sparse --acls --xattrs "--xattrs-include=*" -C /data -cf - . | ssh root@192.168.1.10 docker run --rm -i --network none -v notes_db:/data docker.io/library/debian:trixie-slim tar --numeric-owner --acls --xattrs "'--xattrs-include=*'" -C /data -xpf -
docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "--xattrs-include=*" -C /data -cf - . | sha256sum
ssh root@192.168.1.10 docker run --rm --network none -v notes_db:/data:ro docker.io/library/debian:trixie-slim tar --format=posix --pax-option=delete=atime,delete=ctime --numeric-owner --sort=name --acls --xattrs "'--xattrs-include=*'" -C /data -cf - . | sha256sum
```

Folders copy the same way: make each empty on the new host and put its full path in place of the volume name. A stack's `./data` is under `local-agent/stacks/notes/` in Brine's data folder, or `/var/lib/brine-agent/deploy/stacks/notes/` on a paired host.

4. Change the target, set `engine` to match, type secret values again, then **Plan**. Confirm that the volumes you copied are used, not created. Apply and check the app.
5. Turn back on what you turned off. Saved data and **Go back** stay with the old host.

For PostgreSQL, a dump replaces copying its volume. Stop the services that write first, run `docker exec notes_db pg_dump -U postgres -Fc app > app.dump`, and after deploying load it with `pg_restore --clean --if-exists --exit-on-error -d app`. Delete `app.dump` afterwards.

A rootless host takes no secrets or low ports, and limits file owners. An anonymous volume (64 hex digits) must be copied into a named volume that you add to the recipe.

Delete the old volumes on the old host only after the app works on the new one and has a backup. This cannot be undone.
