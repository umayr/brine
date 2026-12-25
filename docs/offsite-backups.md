# Off-machine backups with restic and rclone

Ready-made Pkl blocks, `restic.pkl` and `rclone.pkl`, that send
[snapshots](snapshots.md) and [scheduled backups](stack-backups.md) to another
machine. They come with `dill@0.40.0`. The commands are ordinary shell in your
recipe's package: Brine runs them and knows nothing else about your data.

**Needs a rootful engine.** Credentials are [secret files](secrets.md), which
rootless Podman does not get. A host or agent too old for a recipe refuses it.
`dill` run by hand takes no snapshots.

## A restic recipe

```pkl
amends "package://pkg.ushd.ca/dill@0.40.0#/dill.pkl"
import "package://pkg.ushd.ca/dill@0.40.0#/dill.pkl"
import "package://pkg.ushd.ca/dill@0.40.0#/restic.pkl"

local offsite = (restic) {
  name = "app" // the stack's name
  address = "rest:http://nas.lan:8000/app"
  secretEnvironment { "RESTIC_REST_USERNAME"; "RESTIC_REST_PASSWORD" }
  mounts { new dill.VolumeMount { volume = "data"; target = "/data" } }
}

config {
  secrets = offsite.secrets
  jobs {
    ["backup-tools"] = offsite.toolsJob
    ["init"] = offsite.initJob
    ["backup"] = offsite.backupJob
  }
  services {
    ["app"] {
      image = "docker.io/library/nginx:1.29"
      mounts { new VolumeMount { volume = "data"; target = "/data" } }
      hooks { beforeUp { new { job = "backup-tools" } } }
      snapshot = offsite.snapshot
    }
  }
  volumes {
    ["data"] {}
    ["backup-tools"] {}
  }
}
```

1. Set the secrets: `backup-password` (the repository's password), and here
   `backup-restic-rest-username` and `backup-restic-rest-password`.
2. Deploy, then **Run job** `init` once. Nothing else creates a repository: until
   then every save and backup fails and says so.
3. For a daily backup, name the job `backup` on the stack's **Backups** tab.

`toolsJob` puts the program into the `backup-tools` volume for the snapshot
block. On a stack that already runs, **Run job** `backup-tools` once.

## Settings of a block

| Setting | Default | Meaning |
|---|---|---|
| `address` | | restic: a repository address. rclone: `remote:path` |
| `name` | | The stack's name; needed for `backupJob` |
| `folder` | `/data` | What is saved and restored |
| `mounts` | none | The data, and anything else the commands need |
| `keep` | 7 | Snapshots per service, and backups, kept |
| `readDays` | 7 | How often a backup is read back in full; 1 is every time |
| `before`, `after` | none | Shell run before a save and after a restore |
| `secretEnvironment` | none | Secrets given to the program as environment variables |
| `password`, `config` | `backup-password`, `backup-rclone` | The program's own secret |
| `image` | a pinned restic or rclone | The program; replace it to move versions |
| `snapshotImage` | `alpine` | Where snapshot commands run; needs `sh` and no entrypoint that replaces it |

An address may hold no password: the block refuses it. Give restic cloud keys
through `secretEnvironment`, such as `AWS_SECRET_ACCESS_KEY` (the secret
`backup-aws-secret-access-key`). Put rclone's in its `rclone.conf`.

## rclone

The same, with `rclone.pkl`, `(rclone)`, `address = "nas:backups"` and no
`secretEnvironment`. The secret `backup-rclone` holds the `rclone.conf` that
defines `nas`. `init` marks the folder; a destination without the mark is
refused.

Each snapshot and backup is a folder with `data.tar` and `data.tar.sha256`,
compared with the source after the copy. The host needs free disk for one
archive of the data.

## Destinations in Settings

**Settings → Backup** saves a destination: name, kind, address, secret
references (never values), how many to keep and how often to read back. On a
stack's **Backups** tab, **Choose** sets these ordinary variables and binds the
secrets it names:

`BACKUP_DESTINATION`, `BACKUP_KIND`, `BACKUP_ADDRESS`, `BACKUP_KEEP`,
`BACKUP_READ_DAYS`, `BACKUP_SECRETS`

The blocks read them, so leave `address`, `keep`, `readDays` and
`secretEnvironment` out of the recipe. Nothing is deployed: press **Plan**.
Changing a destination changes no stack until you choose it there again.
Settings shows which stacks use it.

Two stacks of the same name, from two Brines, must not share a destination: each
would count and remove the other's backups.

## A database

Dump while the database runs, and load the dump into the stopped service's
volume on restore. With PostgreSQL:

```pkl
local db = "docker.io/library/postgres:17"

local offsite = (restic) {
  name = "app"
  folder = "/dump"
  snapshotImage = db
  before = "PGPASSWORD=$(cat /run/secrets/db) pg_dump -h db -U app -Fc -f /dump/app.dump app"
  after = """
    gosu postgres pg_ctl -D "$PGDATA" -w -o "-c listen_addresses= -k /tmp" start
    gosu postgres pg_restore --exit-on-error --clean --if-exists --create -h /tmp -U app -d postgres /dump/app.dump
    gosu postgres pg_ctl -D "$PGDATA" -w stop
    """
  mounts { new dill.VolumeMount { volume = "dump"; target = "/dump" } }
}

config {
  secrets = (offsite.secrets) { new { name = "db" } }
  jobs {
    ["backup-tools"] = offsite.toolsJob
    ["init"] = offsite.initJob
    ["backup"] = (offsite.backupJob) {
      image = db
      dependsOn { "db" }
      secrets { new { name = "db"; target = "/run/secrets/db" } }
      mounts { offsite.toolsMount }
    }
  }
  services {
    ["db"] {
      image = db
      environment { ["POSTGRES_USER"] = "app"; ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db" }
      secrets { new { name = "db"; target = "/run/secrets/db" } }
      mounts { new VolumeMount { volume = "db"; target = "/var/lib/postgresql/data" } }
      hooks { beforeUp { new { job = "backup-tools" } } }
      snapshot = (offsite.snapshot) {
        saveWhile = "running"
        mounts { new VolumeMount { volume = "db"; target = "/var/lib/postgresql/data" } }
        secrets { new { name = "db"; target = "/run/secrets/db" } }
      }
    }
  }
  volumes { ["db"] {}; ["dump"] {}; ["backup-tools"] {} }
}
```

## Restore on another machine

**History** restores snapshots on the host that took them. After losing that
host, take the data from the destination yourself, into an empty volume. You
need the password or `rclone.conf`; keep a copy somewhere else.

These commands work with `podman` in place of `docker`. A stack's volume is
`<stack>_<volume>`, here `app_data`. Deploy the stack on the new machine, stop
it, fill the empty volume, then start it.

With restic (for a REST server, pass its two variables too):

```sh
read -rs RESTIC_PASSWORD; export RESTIC_PASSWORD
repo=rest:http://nas.lan:8000/app
restic() { docker run --rm -e RESTIC_PASSWORD -v app_data:/data docker.io/restic/restic:0.18.1 -r "$repo" "$@"; }
restic snapshots                      # backups are tagged backup-…, snapshots dill-…
restic restore ID:/data --target /data
```

With rclone:

```sh
rc() { docker run --rm -v "$PWD/rclone.conf:/rclone.conf:ro" -v fetched:/fetched docker.io/rclone/rclone:1.71.2 --config /rclone.conf "$@"; }
rc lsf nas:backups/app                # pick a backup
rc copy nas:backups/app/backup-ID /fetched
docker run --rm -v fetched:/fetched:ro -v app_data:/data docker.io/library/alpine:3.22 sh -c 'cd /fetched && sha256sum -c data.tar.sha256 && tar -xf data.tar -C /data'
docker volume rm fetched
```

For the PostgreSQL recipe, fetch the dump into a volume of its own (with restic,
mount `fetched:/data` and restore `ID:/dump`; with rclone, unpack into it). Then
load it into the new, running database, whose container `docker ps` names:

```sh
docker run --rm -v fetched:/fetched:ro docker.io/library/alpine:3.22 cat /fetched/app.dump |
  docker exec -i DB-CONTAINER pg_restore --exit-on-error --clean --if-exists --create -U app -d postgres
```

## What happens when something is wrong

| Case | Result |
|---|---|
| Destination missing, wrong password, full | The save fails, so the update stops and the service runs as before |
| Snapshot missing or damaged at restore | Nothing is deleted; the restore fails |
| restic cannot reach the server | It retries for about 15 minutes. Set `timeout` on the snapshot block to stop sooner |
| A run was cut off | restic may leave a lock, and removal or cleanup can fail for 30 minutes |

## Cost

- A deploy that saves uploads the data and reads that snapshot back.
- A daily backup uploads once, and downloads all of it every `readDays`. With
  `keep` below `readDays`, restic reads back more often.
- Removing an expired restic snapshot forgets it; the space is freed by the next
  backup job's prune. Without a backup job, run `restic prune` yourself.
