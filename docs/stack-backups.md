# Scheduled stack backups

A stack's backup [saves its data](#save-the-stacks-data) or runs one of its
**jobs**. Brine runs it daily or weekly, and on **Backup**, and records how it
ended. This is not [Brine's own backup](control-plane-recovery.md) or the
[snapshots](snapshots.md) before an update. Needs [webhooks](webhooks.md) on.

**A success means only that the save or the command reported success.** Brine
restores and tests nothing, and does not know where a job keeps its data.
[Check a backup yourself](#check-a-backup).

## Set up

1. Give a service a [snapshot block](snapshots.md) and deploy the stack, or
   [add a job](#add-a-job) and bind its secrets.
2. On the stack's **Backups** tab choose **What** (Stack data or A job), **When**
   (daily or one weekday), a time, an IANA time zone (a new schedule starts with
   your browser's), and the age after which the last backup needs attention. That
   age is 36 hours, or 180 for a weekly schedule, until you set your own.
3. Click **Backup** once, to see that it works.

**Stack data** is offered when a service of the deployed stack has a snapshot
block, as the record of that deploy says; the host is not asked. A block that is
only in the saved file is offered after a deploy. While what is deployed is not
known (the last deploy did not succeed, a recover came since, or the records
cannot be read), the tab says so, and only a schedule that saves it already keeps
the choice.

The jobs offered are those of the saved stack file, the ones
[Run job](deploying.md#jobs) has. No other job can be saved, and none while the
file cannot be read. If the job leaves the file, the tab says so and **Backup**
is off; the API and [runs](runs.md) refuse it too. The schedule stays, and each
run is recorded as not run, until you choose another or remove it.

Owner only, in a signed-in browser. The schedule has no credential and does not
expire. It is bound to the stack's target: after moving the stack, save it again.
A job runs like [Run job](deploying.md#jobs), with current files, variables and
secrets; the services it depends on must be running.

## Save the stack's data

It saves the data of the services with a [snapshot block](snapshots.md) and
changes nothing else. Each service stops while it is saved, unless its block has
`saveWhile = "running"`. A stack has one backup schedule, of either kind.

- It runs the files of the last successful deploy on the stack's present host,
  never newer ones. A later deploy that certainly changed no container, such as
  one that was rolled back or declined, is passed over.
- Nothing is sent without such a deploy, when a later one failed and may have
  changed something or its outcome is unknown, when a recover since may have
  changed the containers, when its files are gone, the engine changed, variables
  or secrets changed since, or it has no snapshot block: deploy the stack. Where
  approval is required, that deploy must have been approved; the save needs no
  second person.
- When none of the services to save is running, the run is **Skipped**. It
  raises no alert, but the backup is late once the age limit passes (by default
  36 hours, or 180 for a weekly schedule).
- Brine waits up to 24 hours for it.
- Expired snapshots are [deleted](snapshots.md#deleting-expired-snapshots) after
  a successful save, where they have a remove command.
- History lists it as a backup, and its snapshots are restored like any other.
  A failed one alerts as a failed job backup does.

## Add a job

Add it under `jobs` in the stack file and save, then press **Refresh** on the
**Backups** tab. `trigger = "manual"` keeps it out of deploys. The
[restic and rclone blocks](offsite-backups.md) have one ready that does all of
the following; otherwise start from the [Postgres example](#example-postgres).

## What the command must do

- Write to a temporary name, then rename, so a failed run never looks like a
  backup.
- **Delete its own old backups.** Brine removes nothing.
- Fail on any error (`set -eu`), including a missing destination, or an unmounted
  NAS fills the local disk and reports success.
- `BRINE_BACKUP_ID` names the run (e.g. `20260105T030000Z-9f2c1a7b`). It is unset
  when the job runs any other way.

## Example: Postgres

```pkl
secrets { "db" }
jobs {
  ["backup"] {
    trigger = "manual"
    image = "docker.io/library/postgres:17"
    dependsOn { "db" }
    environment {
      ["BACKUP_ID"] = read?("env:BRINE_BACKUP_ID") ?? "manual"
    }
    secrets { ["db"] {} }
    command { "sh"; "-c"; """
      set -eu
      test -f /backups/.mounted
      export PGPASSWORD="$(cat /run/secrets/db)"
      pg_dump -h db -U app -Fc -f "/backups/app-$BACKUP_ID.tmp" app
      mv "/backups/app-$BACKUP_ID.tmp" "/backups/app-$BACKUP_ID.dump"
      find /backups -name 'app-*.dump' -mtime +14 -delete
      find /backups -name 'app-*.tmp' -mtime +1 -delete
      """ }
    mounts {
      ["/backups"] { bind = "/mnt/nas/backups/app" }
    }
  }
}
```

Create the empty `.mounted` file on the NAS once. `db` is a [secret](secrets.md);
never put passwords in variables. Do not make the job a `beforeUp` or `afterJobs`
prerequisite: its ID changes each run, so a deploy would not count it as run.

## Restore

Saved stack data is restored from the stack's History, as
[snapshots](snapshots.md#restore) are.

Brine does not restore a job's backup: you do, with the tool that made it. Find it
where the job wrote it (the **Backup ID** names the run), restore it into an
empty place and check it, then stop what writes the data, put it back and start
it again.

- A [restic or rclone](offsite-backups.md#restore-on-another-machine) block's
  backup.
- A dump of your own job: restore it as in [Check a backup](#check-a-backup),
  then into the real database with the same tool.

## Check a backup

Do this after setting up, and when the database or its version changes. Run it
where the backup folder is readable, with your file name and a query whose answer
you know (`podman` works too):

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

It restores into a temporary database inside a container with no network and
read-only backups, then removes it, so the live database is untouched.

- An error means the backup cannot be restored as it is; a low count or missing
  table means it lacks what you expect.
- Use the database's image: same major version and extensions.
- It needs disk for a copy of the database. `Permission denied` means the
  `postgres` user cannot read the folder.
- It does not show your application starts with it. Keep the application's
  secrets somewhere other than this server.

## Results

| Shown | Meaning |
|---|---|
| Succeeded, Failed | What the host reported |
| Did not run | Refused before sending (host not connected, stack busy) |
| Skipped | Not started within an hour of its time, last outcome unknown, Brine was not running, or no service to save was running |
| Unknown | No final answer (also after 2 hours, or 24 for saved data). **Never sent again** |

A run waits for other work on the stack and may start up to an hour late. An
unknown run holds later ones until you check the target and resolve it under
**Settings → Webhooks** (unresolved requests), and acknowledge it in the stack's
History if listed. A job with no known exit is retried only by you, with **Run
job**. The newest run is kept while the schedule exists; older ones follow
`--webhooks-retention`. Attention lists failed, not run, skipped, unknown and
overdue backups; [metrics](metrics.md) carry the last result and last success.

## API

Owner session or API token:

```sh
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/stacks/local/app/backup
curl -X POST -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/stacks/local/app/backup
```

`GET` returns the schedule, last run and `restore_proven: false`; `job` is empty
for saved data, and `day` (`mon` to `sun`) is there for a weekly schedule.
`POST` is Back up now, of either kind: `202` with request and backup IDs, or
`409` if nothing started, such as when the stack file no longer has the job.
