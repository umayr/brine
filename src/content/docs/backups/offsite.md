---
title: Back up to another machine
description: Send saved data and daily backups to another machine with the restic or rclone blocks.
---

Send your app's backups to another machine with restic or rclone.

The blocks send [data saved before updates](/backups/data/) and [daily backups](/backups/daily/). They need a rootful engine.

## Set up restic

:::caution
Keep a copy of the repository password somewhere else. Without it the backups cannot be read.
:::

1. Add the block to your recipe:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   import "dill:helpers" as dill

   name = "notes"
   local offsite = (dill.restic) {
     name = "notes" // the stack's name
     address = "rest:http://192.168.1.10:8000/notes"
     secretEnvironment { "RESTIC_REST_USERNAME"; "RESTIC_REST_PASSWORD" }
     mounts { ["/data"] { volume = "data" } }
   }

   secrets = offsite.secrets
   jobs {
     ["backup-tools"] = offsite.toolsJob
     ["init"] = offsite.initJob
     ["backup"] = offsite.backupJob
   }
   services {
     ["app"] {
       image = "docker.io/library/nginx:1.29"
       healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
       mounts { ["/data"] { volume = "data" } }
       hooks { beforeUp { ["backup-tools"] {} } }
       snapshot = offsite.snapshot
     }
   }
   volumes { ["data"] {}; ["backup-tools"] {} }
   ```

2. Set the secrets `backup-password`, `backup-restic-rest-username` and `backup-restic-rest-password`.
3. Deploy, then press **Run job** on `init` once. Until then every save and backup fails.
4. If the stack was already running, also run `backup-tools` once.
5. For a daily backup, choose the job `backup` on the **Backups** tab.

Because `backup-tools` runs before each update, Brine cannot [roll back](/stacks/going-back/) this stack after a failed one. It refuses automatic updates too, until you turn off **Roll back a failed automatic deploy**: press the stack's name, then **Change** beside **Updates**.

Give each stack its own `address`. Two stacks of the same name that share one remove each other's backups, even from two hosts or two Brines.

## Use rclone instead

Write `(dill.rclone)`, an `address` such as `"nas:backups"` and no `secretEnvironment`. Put the `rclone.conf` that defines `nas` in the secret `backup-rclone`. Run `init` once. The host needs free disk for one archive of the data.

## Get the data back on another host

**Restore data** works only on the host that saved the copy. If you lose it, deploy the stack on a new host and press **Stop**. Then fill its volume, here `notes_data`.

:::caution
These commands replace what is in the volume or database. Check the name and the ID first.
:::

With restic, type the three passwords and names when the shell waits:

```sh
read -rs RESTIC_PASSWORD; export RESTIC_PASSWORD
read -r RESTIC_REST_USERNAME; export RESTIC_REST_USERNAME
read -rs RESTIC_REST_PASSWORD; export RESTIC_REST_PASSWORD
r() { docker run --rm -e RESTIC_PASSWORD -e RESTIC_REST_USERNAME -e RESTIC_REST_PASSWORD -v notes_data:/data docker.io/restic/restic:0.18.1 -r rest:http://192.168.1.10:8000/notes "$@"; }
r snapshots
r restore ID:/data --target /data --delete
```

Daily backups are tagged `backup-…` and saves before updates `dill-…`.

With rclone, put your `rclone.conf` in the current folder:

```sh
rc() { docker run --rm -v "$PWD/rclone.conf:/rclone.conf:ro" -v fetched:/fetched docker.io/rclone/rclone:1.71.2 --config /rclone.conf "$@"; }
rc lsf nas:backups/notes
rc copy nas:backups/notes/backup-ID /fetched
docker run --rm -v fetched:/fetched:ro -v notes_data:/data docker.io/library/alpine:3.22 sh -c 'cd /fetched && sha256sum -c data.tar.sha256 && find /data -mindepth 1 -delete && tar -xf data.tar -C /data'
docker volume rm fetched
```

<details>
<summary>Back up a PostgreSQL database</summary>

This dumps the database while it runs. A restore loads the dump while the service is stopped.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

import "dill:helpers" as dill

name = "notes"
local db = "docker.io/library/postgres:17"
local offsite = (dill.restic) {
  name = "notes"
  address = "rest:http://192.168.1.10:8000/notes"
  folder = "/dump"
  snapshotImage = db
  before = "PGPASSWORD=$(cat /run/secrets/db) pg_dump -h db -U app -Fc -f /dump/app.dump app"
  after = """
    gosu postgres pg_ctl -D "$PGDATA" -w -o "-c listen_addresses= -k /tmp" start
    gosu postgres pg_restore --exit-on-error --clean --if-exists --create -h /tmp -U app -d postgres /dump/app.dump
    gosu postgres pg_ctl -D "$PGDATA" -w stop
    """
  mounts { ["/dump"] { volume = "dump" } }
}

secrets = (offsite.secrets) { "db" }
jobs {
  ["backup-tools"] = offsite.toolsJob
  ["init"] = offsite.initJob
  ["backup"] = (offsite.backupJob) {
    image = db
    dependsOn { "db" }
    secrets { ["db"] {} }
    mounts { ...offsite.toolsMounts }
  }
}
services {
  ["db"] {
    image = db
    environment { ["POSTGRES_USER"] = "app"; ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db" }
    healthcheck { test { "pg_isready"; "-U"; "app" } }
    secrets { ["db"] {} }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
    hooks { beforeUp { ["backup-tools"] {} } }
    snapshot = (offsite.snapshot) {
      saveWhile = "running"
      mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
      secrets { ["db"] {} }
    }
  }
}
volumes { ["db"] {}; ["dump"] {}; ["backup-tools"] {} }
```

</details>

<details>
<summary>Get a database dump back on another host</summary>

Fetch the dump into a volume named `fetched`. With restic, mount `fetched:/fetched` in place of the data volume and restore `ID:/dump` to `/fetched`.

Stop the app that uses the database, start the database and load the dump. `docker ps` shows its container's name.

```sh
docker run --rm -v fetched:/fetched:ro docker.io/library/alpine:3.22 cat /fetched/app.dump |
  docker exec -i DB-CONTAINER pg_restore --exit-on-error --clean --if-exists --create -U app -d postgres
docker volume rm fetched
```

</details>

<details>
<summary>Change settings, or pick a destination in Brine</summary>

| Setting | Default | Meaning |
|---|---|---|
| `folder` | `/data` | What is saved and restored |
| `keep` | 7 | Saved copies and backups kept |
| `readDays` | 7 | How often a backup is read back in full; 1 is every time |
| `before`, `after` | none | Shell run before a save and after a restore |

The address must hold no password. Give cloud keys in `secretEnvironment`, such as `AWS_SECRET_ACCESS_KEY` (secret `backup-aws-secret-access-key`).

To reuse a destination, open **Settings → Backup**, fill in **Add a destination** and press **Save destination**. On a stack's **Backups** tab, pick it, press **Choose**, then **Plan**. Leave `address`, `keep`, `readDays` and `secretEnvironment` out of the recipe.

</details>

<details>
<summary>If a backup or restore fails</summary>

| Case | Result |
|---|---|
| Destination missing, full or wrong password | The save fails, so the update stops |
| Copy missing or damaged at restore | Nothing is deleted |
| restic cannot reach the server | It retries for about 15 minutes |
| A run was cut off | A restic lock can block cleanup for 30 minutes |

Removing an expired restic copy frees space at the next backup job. Without one, run `restic prune` yourself.

</details>
