# Scheduled stack backups

A stack can name one of its **manual jobs** as its backup. Brine runs it daily
and on **Back up now**, and records how it ended. (This is not Brine's
[backup of its own state](control-plane-recovery.md), and not
[snapshots](snapshots.md), which save data before an update.)

Known limits for backups and snapshots, with what to do: [known limits](known-limits.md).

**Not proven.** A successful backup means the job's command reported success.
Brine does not restore anything and tests no restore. It does not know where or
how the data is kept, or whether what was written can be read back.
[Check a backup yourself](#check-a-backup).

## The command's duties

- **Write to a temporary name, then rename it**, so that a run that fails or is
  cut off never looks like a backup.
- **Delete its own old backups.** Brine removes nothing.
- **Fail when something goes wrong** (`set -eu`), including when the place it
  writes to is not there. A NAS that is not mounted otherwise fills the local
  disk and reports success.
- Use `BRINE_BACKUP_ID` to name the run. Brine sets a new one for each run and
  shows it on the page, such as `20260105T030000Z-9f2c1a7b`. It is not set when
  the job is run any other way.

## Example: Postgres

```pkl
config {
  secrets { new { name = "db" } }
  jobs {
    ["backup"] {
      trigger = "manual"
      image = "docker.io/library/postgres:17"
      dependsOn { "db" }
      environment {
        ["BACKUP_ID"] = read?("env:BRINE_BACKUP_ID") ?? "manual"
      }
      secrets { new { name = "db"; target = "/run/secrets/db" } }
      command = List("sh", "-c", """
        set -eu
        test -f /backups/.mounted
        export PGPASSWORD="$(cat /run/secrets/db)"
        pg_dump -h db -U app -Fc -f "/backups/app-$BACKUP_ID.tmp" app
        mv "/backups/app-$BACKUP_ID.tmp" "/backups/app-$BACKUP_ID.dump"
        find /backups -name 'app-*.dump' -mtime +14 -delete
        find /backups -name 'app-*.tmp' -mtime +1 -delete
        """)
      mounts {
        new BindMount { source = "/mnt/nas/backups/app"; target = "/backups" }
      }
    }
  }
}
```

Create the empty file `.mounted` in the backup folder on the NAS once; the
command then fails when the folder is not mounted. The password is a
[secret](secrets.md) named `db`: bind it on the stack's **Variables** tab, or
provide the file yourself. Do not put passwords in stack variables, which are
visible in plans and container inspection.

Do not make the backup job a `beforeUp` or `afterJobs` prerequisite: its
`BRINE_BACKUP_ID` changes each run, so a deploy would not count it as run.

## Check a backup

Do this once after you set up a backup, and again when the database or its
version changes. For the example above, run this on a machine that can read the
backup folder, with your file name and a query whose answer you know:

```sh
docker run --rm --network none --user postgres -v /mnt/nas/backups/app:/backups:ro docker.io/library/postgres:17 sh -c '
  set -eu
  initdb -D /tmp/db -U check --auth=trust >/dev/null
  pg_ctl -D /tmp/db -w -o "-k /tmp -c listen_addresses=" -l /tmp/log start >/dev/null
  export PGHOST=/tmp PGUSER=check
  createdb app
  pg_restore --exit-on-error --no-owner --no-privileges -d app "/backups/$1"
  psql -v ON_ERROR_STOP=1 -d app -c "$2"
' check app-20260105T030000Z-9f2c1a7b.dump "select count(*) from users"
```

It restores the backup into a temporary database inside that container and
prints the query's answer. The container has no network and cannot write to the
backups, so it cannot reach the live database, and it is removed when it ends.
With Podman, write `podman` instead of `docker`.

- An error means that this backup can't be restored as it is. An answer that is
  too low, or an unknown table, means that it does not hold what you expect.
- Use the image of the database: the same major version, with the same
  extensions.
- It needs free disk space for a copy of the database, under the engine's own
  folder.
- `Permission denied` on the file means that the `postgres` user in the
  container can't read the backup folder.
- It checks the data, not that your application starts with it. Keep the
  application's own secrets somewhere other than this server as well.

## Schedule it

On the stack's page open **Backups**, name the job, set a daily time and an IANA
time zone, and how old the last backup may get (36 hours by default) before it
needs attention. Then use **Back up now** once to check it. Brine cannot check
that the name is a manual job of the stack before it runs.

Backups use Brine's [schedules](webhooks.md#daily-stack-operations), so webhooks
must be enabled. Only the owner can set one up, in a signed-in browser. A backup
schedule has no credential and does not expire. It is bound to the target the
stack deploys to; after moving the stack, save the schedule again.

The job runs on the stack's target as **Run job** does, with the stack's current
files, variables and secrets. The services it depends on must be running.

## What is recorded

| Shown | Meaning |
|---|---|
| Succeeded, Failed | what the host reported for the job |
| Did not run | refused before anything was sent, such as a host that is not connected or a stack that is busy |
| Skipped | it could not start within an hour of its time, the stack's last outcome was unknown, or Brine was not running within the hour |
| Unknown | no final answer; it is **never sent again** |

A run waits for other work on its stack and may start
[up to an hour late](webhooks.md#daily-stack-operations). An unknown run holds later runs until you
inspect the target and mark it in **Settings → Webhooks → unresolved requests**,
and acknowledge it in the stack's History if it is listed there. A job whose
last attempt has no known exit is retried only by you, with **Run job**.

A run is waited for up to two hours; after that it is unknown. The newest run
stays recorded for as long as the schedule exists; older ones follow the webhook
retention. **Attention** lists a backup that failed, did not run, was skipped,
is unknown, or is older than its limit. Runs that reach the host, and refusals,
produce the same operation events as other scheduled actions, with the action
`backup`; skipped runs produce none.

The [metrics page](metrics.md) carries the last backup's result and time and
the time of the last success.

## API

For the owner's session or API token:

```sh
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/stacks/app/backup
curl -X POST -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/stacks/app/backup
```

`GET` returns the schedule, the last run and `restore_proven: false`. `POST` is
**Back up now**; it answers 202 with the request and backup IDs, or 409 when
nothing was started.
