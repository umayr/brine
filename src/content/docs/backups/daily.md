---
title: Back up every day
description: Run one of a stack's jobs as its backup every day, and check that the result can be restored.
---

Run a backup of an app every day and see how it ended.

The backup is a [job](/stacks/jobs/) that you write, or one from [restic or rclone](/backups/offsite/).

:::caution
A success means only that the command said so. Brine restores and tests nothing, so [check a backup](#check-a-backup) yourself.
:::

## Write the job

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

A job of your own must do the same: write a temporary name then rename, fail on any error, and delete its old backups. Brine removes nothing. `BRINE_BACKUP_ID` names each run.

## Set the schedule

1. Save the file, set the [secret](/stacks/secrets/) and deploy.
2. On the **Backups** tab, choose the **Job**, **Daily at**, **Time zone** and **Overdue after (hours)**, 36 by default. Press **Save schedule**.
3. Press **Backup** once to see that it works.

![The Backups tab of a stack with a daily backup and its last runs](shot:backups-tab)

Failures and overdue backups show under **Needs attention**.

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

The live data is not touched. Keep the app's passwords somewhere other than this server.

## Get the data back

No button restores a backup of your own job: [**Restore data**](/backups/data/#restore-data) is only for data saved before updates.

1. Find the file. The **Backup ID** names the run.
2. Restore it into an empty place and check it.
3. Stop what writes the data.
4. Put the data back and start the app.

<details>
<summary>If a run did not succeed</summary>

| Shown | Meaning |
|---|---|
| Succeeded, Failed | What the host reported |
| Did not run | Refused before sending, for example the host was away |
| Skipped | Not started within an hour of its time, for example Brine was not running, or the last run is unknown |
| Unknown | No answer, also after 2 hours. Never sent again |

An unknown run holds later ones. Check the host, then mark it under **Settings → Webhooks**. Press **Unblock** in **History** if it is listed.

</details>

<details>
<summary>If you cannot save the schedule or press Backup</summary>

- Only an owner signed in with a browser can set the schedule.
- Webhooks must be on, as they are by default.
- After you move the stack, save the schedule again.
- If the job leaves the file, **Backup** is off and daily runs are recorded as not run.

</details>
