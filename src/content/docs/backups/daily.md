---
title: Back up on a schedule
description: Save a stack's data or run a backup job, daily or weekly, and get it back.
---

Back up an app's data every day or week.

:::caution
Brine does not test a backup. [Check one](#check-a-backup), or restore it once, before you need it.
:::

## Set the schedule

**Stack data** is the common way.

1. [Add a `snapshot` block](/backups/data/#add-it-to-a-service) to each service with data.
2. Deploy.
3. On the **Backups** tab, choose **Stack data**, then **Daily** or a weekday under **When**.
4. Set **Time** and **Time zone**, then press **Save schedule**.
5. Press **Backup** once to see that it works.

![The Backups tab of a stack with a daily backup and its last runs](shot:backups-tab)

Services stop, save and start one at a time, unless `saveWhile = "running"`. [Send the copies to another machine](/backups/offsite/).

**Needs attention** shows failed backups, and overdue ones after 36 hours, or 180 weekly. **Overdue after (hours)** changes that. It also lists stacks with data and **No backup**. Press **Not needed** where that is fine.

## Write the job

Use a job of your own to dump a database while the app runs.

1. Create an empty file `.mounted` in the backup folder on the NAS.
2. Add a `backup` job to the stack:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   name = "notes"
   secrets { "db" }
   services {
     ["db"] {
       image = "docker.io/library/postgres:17"
       environment { ["POSTGRES_USER"] = "app"; ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db" }
       healthcheck { test { "pg_isready"; "-U"; "app" } }
       secrets { ["db"] {} }
       mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
     }
   }
   jobs {
     ["backup"] {
       trigger = "manual"
       image = "docker.io/library/postgres:17"
       dependsOn { "db" }
       environment { ["BACKUP_ID"] = read?("env:BRINE_BACKUP_ID") ?? "manual" }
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
       mounts { ["/backups"] { bind = "/mnt/nas/backups/notes" } }
     }
   }
   volumes { ["db"] {} }
   ```

3. Set the [secret](/stacks/secrets/), deploy, and [set the schedule](#set-the-schedule) with **A job** and this **Job**.

A job with a [`schedule` in its recipe](/stacks/scheduled-jobs/) needs none here: with both it runs twice.

Any job must write a temporary name then rename, fail on errors and delete old backups. `BRINE_BACKUP_ID` names each run.

## Check a backup

Do this after setting up, and when the database changes version. Run it where the backup folder is readable, with your file and a query you know the answer to:

```sh
docker run --rm --network none --user postgres -v /mnt/nas/backups/notes:/backups:ro docker.io/library/postgres:17 sh -c '
  set -eu
  initdb -D /tmp/db -U check --auth=trust >/dev/null
  pg_ctl -D /tmp/db -w -o "-k /tmp -c listen_addresses=" -l /tmp/log start >/dev/null
  export PGHOST=/tmp PGUSER=check
  createdb app
  pg_restore --exit-on-error --no-owner --no-privileges -d app "/backups/$1"
  psql -v ON_ERROR_STOP=1 -d app -c "$2"
' check app-20260105T030000Z-9f2c1a7b.dump "select count(*) from users"
```

Keep the app's passwords somewhere other than this server.

## Get the data back

For stack data, use [**Restore data**](/backups/data/#restore-data) in **History**. No button restores a job of your own:

1. Find the file. The **Backup ID** names the run.
2. Restore it into an empty place and check it.
3. Stop what writes the data.
4. Put the data back and start the app.

<details>
<summary>If a run did not succeed</summary>

| Shown | Meaning |
|---|---|
| Succeeded, Saved, Failed | What the host reported |
| Did not run | Refused before sending, for example the host was away |
| Skipped | Not started within an hour of its time, or the last run is unknown, or no service to save was running |
| Unknown | No answer, also after 2 hours (24 for stack data). Never sent again |

An unknown run holds later ones. Check the host, then mark it under **Settings → Webhooks**. Press **Unblock** in **History** if it is listed.

</details>

<details>
<summary>If you cannot save the schedule or press Backup</summary>

- Only an owner signed in with a browser can set the schedule.
- After you move the stack, save the schedule again.
- If the job leaves the file, **Backup** is off and daily runs are recorded as not run.

</details>

<details>
<summary>If stack data is refused or not saved</summary>

Brine sends the files of the last deploy, never newer ones. Deploy again if variables or secrets changed, the deploy failed or you recovered. Where approval is required, that deploy must have been approved.

A privileged service needs `saveWhile = "running"`. So does a service whose network another running service uses.

Scheduled copies and those saved before updates each have their own `keep` count.

</details>
