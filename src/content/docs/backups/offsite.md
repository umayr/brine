---
title: Back up to another machine
description: Send saved data and daily backups to another machine with the restic or rclone blocks.
---

Keep your app's data on another machine. Ready-made recipe blocks send [data saved before updates](/backups/data/) and [daily backups](/backups/daily/) with restic or rclone.

They need a rootful engine, since the passwords are [secrets](/stacks/secrets/).

## restic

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
    mounts { ["/data"] { volume = "data" } }
    hooks { beforeUp { ["backup-tools"] {} } }
    snapshot = offsite.snapshot
  }
}
volumes { ["data"] {}; ["backup-tools"] {} }
```

1. Set the secrets: `backup-password` (the repository's password), `backup-restic-rest-username` and `backup-restic-rest-password`.
2. Deploy, then **Run job** `init` once. Until then every save and backup fails. On a stack that already runs, also run `backup-tools` once.
3. For a daily backup, choose the job `backup` on the **Backups** tab.

:::caution
Keep a copy of the repository password somewhere else. Without it the backups cannot be read.
:::

The address must hold no password. Give cloud keys in `secretEnvironment`, such as `AWS_SECRET_ACCESS_KEY` (secret `backup-aws-secret-access-key`).

## rclone

Use `(dill.rclone)`, an `address` such as `"nas:backups"` and no `secretEnvironment`. The secret `backup-rclone` holds the `rclone.conf` that defines `nas`. Run `init` once. The host needs free disk for one archive of the data.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `folder` | `/data` | What is saved and restored |
| `keep` | 7 | Saved copies and backups kept |
| `readDays` | 7 | How often a backup is read back in full; 1 is every time |
| `before`, `after` | none | Shell run before a save and after a restore |

## Pick a destination in Brine

Under **Settings → Backup**, fill in **Add a destination** and press **Save destination**. On a stack's **Backups** tab, pick it and press **Choose**. It sets variables and secret bindings, so leave `address`, `keep`, `readDays` and `secretEnvironment` out of the recipe. Then **Plan**.

Two stacks with the same name, on two hosts or from two Brines, must not share a destination: they would remove each other's backups.

## Back up a database

Dump while the database runs, and load the dump into the stopped service's volume on restore. With PostgreSQL:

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

## Get the data back on another machine

**Restore data** works only on the host that saved the copy. If you lose that host, deploy the stack on a new one and press **Stop**. Then fill its volume by hand. Here the volume is `notes_data`.

:::caution
These commands replace what is in the volume. Check the volume's name and the ID first.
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

In the list, daily backups are tagged `backup-…` and saves before updates `dill-…`.

With rclone, put your `rclone.conf` in the current folder:

```sh
rc() { docker run --rm -v "$PWD/rclone.conf:/rclone.conf:ro" -v fetched:/fetched docker.io/rclone/rclone:1.71.2 --config /rclone.conf "$@"; }
rc lsf nas:backups/notes
rc copy nas:backups/notes/backup-ID /fetched
docker run --rm -v fetched:/fetched:ro -v notes_data:/data docker.io/library/alpine:3.22 sh -c 'cd /fetched && sha256sum -c data.tar.sha256 && find /data -mindepth 1 -delete && tar -xf data.tar -C /data'
docker volume rm fetched
```

For the database recipe, fetch the dump into a volume named `fetched`: with restic, mount `fetched:/fetched` in place of the data volume and restore `ID:/dump` to `/fetched`. Stop the app that uses the database, start the database and load the dump. `docker ps` shows its container's name:

```sh
docker run --rm -v fetched:/fetched:ro docker.io/library/alpine:3.22 cat /fetched/app.dump |
  docker exec -i DB-CONTAINER pg_restore --exit-on-error --clean --if-exists --create -U app -d postgres
docker volume rm fetched
```

## When something is wrong

| Case | Result |
|---|---|
| Destination missing, full or wrong password | The save fails, so the update stops |
| Copy missing or damaged at restore | Nothing is deleted |
| restic cannot reach the server | It retries for about 15 minutes |
| A run was cut off | A restic lock can block cleanup for 30 minutes |

Removing an expired restic copy frees space at the next backup job. Without one, run `restic prune` yourself.
