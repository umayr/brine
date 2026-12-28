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

Under **Settings → Backup**, **Add a destination** with its address, secret references, how many to keep and how often to read back. On a stack's **Backups** tab, pick it and press **Choose**. It sets variables and secret bindings, so leave `address`, `keep`, `readDays` and `secretEnvironment` out of the recipe. Then **Plan**.

Two stacks of the same name, from two Brines, must not share a destination: they would remove each other's backups.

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

## Restore on another machine

**History** restores only on the host that saved the copy. After losing that host, deploy the stack on a new one, stop it and fill its empty volume. Here the volume is `notes_data`:

```sh
read -rs RESTIC_PASSWORD; export RESTIC_PASSWORD
docker run --rm -e RESTIC_PASSWORD -v notes_data:/data docker.io/restic/restic:0.18.1 -r rest:http://192.168.1.10:8000/notes snapshots
docker run --rm -e RESTIC_PASSWORD -v notes_data:/data docker.io/restic/restic:0.18.1 -r rest:http://192.168.1.10:8000/notes restore ID:/data --target /data
```

For a REST server, also pass its user name and password variables. With rclone, copy `notes/backup-ID` into a volume, check it with `sha256sum -c data.tar.sha256` and unpack `data.tar` into the data volume.

For the database recipe, fetch the dump into a volume of its own, start the new database and load it. `docker ps` shows the container's name:

```sh
docker run --rm -v fetched:/fetched:ro docker.io/library/alpine:3.22 cat /fetched/app.dump |
  docker exec -i DB-CONTAINER pg_restore --exit-on-error --clean --if-exists --create -U app -d postgres
```

## When something is wrong

| Case | Result |
|---|---|
| Destination missing, full or wrong password | The save fails, so the update stops |
| Copy missing or damaged at restore | Nothing is deleted |
| restic cannot reach the server | It retries for about 15 minutes |
| A run was cut off | A restic lock can block cleanup for 30 minutes |

Removing an expired restic copy frees space at the next backup job. Without one, run `restic prune` yourself.
