---
title: Back up on a schedule
description: Save a stack's data or run a backup job, daily or weekly, and get it back.
---

Back up an app's data every day or week.

:::caution
Brine does not test a backup. [Check one](#check-a-backup), or restore it once, before you need it.
:::

## Set the schedule

Saving the app's data with a `snapshot` block is the common way.

1. [Add a `snapshot` block](/backups/data/#add-it-to-a-service) to each service with data.
2. Add the time to each block:

   ```pkl
   schedule { at = "03:30" }
   ```

3. Deploy.
4. On the **Backups** tab, press **Backup** once to see that it works.

![The Backups tab of a stack with its last backup and the next one](shot:backups-tab)

The service stops while it is saved, unless `saveWhile = "running"`. [Other times](/stacks/scheduled-jobs/#add-the-schedule) work as for a job. [Send the copies to another machine](/backups/offsite/).

The dashboard shows a save that failed or was missed, and stacks with data and **No backup**. Press [**Hide**](/start/getting-around/#put-a-message-aside) where that is fine.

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
       schedule { at = "03:30" }
       secrets { ["db"] {} }
       command { "sh"; "-c"; """
         set -eu
         test -f /backups/.mounted
         export PGPASSWORD="$(cat /run/secrets/db)"
         f="/backups/app-$(date -u +%Y%m%dT%H%M%SZ)"
         pg_dump -h db -U app -Fc -f "$f.tmp" app
         mv "$f.tmp" "$f.dump"
         find /backups -name 'app-*.dump' -mtime +14 -delete
         find /backups -name 'app-*.tmp' -mtime +1 -delete
         """ }
       mounts { ["/backups"] { bind = "/mnt/nas/backups/notes" } }
     }
   }
   volumes { ["db"] {} }
   ```

3. Set the [secret](/stacks/secrets/) and deploy.
4. On the **Backups** tab, choose the job under **Backup job** and press **Save**.
5. Press **Backup** once to see that it works.

Any job must write a temporary name then rename, fail on errors and delete old backups. Give each run's file its own name, such as the time, or it replaces the last backup.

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
' check app-20260105T033000Z.dump "select count(*) from users"
```

Keep the app's passwords somewhere other than this server.

## Get the data back

For stack data, use [**Restore data**](/backups/data/#restore-data) in **History**. No button restores a job of your own:

1. Find the file by the time in its name.
2. Restore it into an empty place and check it.
3. Stop what writes the data.
4. Put the data back and start the app.

<details>
<summary>If the Backups tab shows a problem</summary>

| You see | Do |
|---|---|
| **Failed** | Open the run on the **Jobs** tab, or the save in **History** |
| **Unknown** | Check the host. Press **Unblock** in **History** if it is listed |
| **Paused** | Press **Resume** on the **Jobs** tab |
| **Not scheduled** | Give the job a `schedule` and deploy |
| **Job gone** | Choose another job under **Backup job** |
| **No scheduled job or save deployed** | Add a `schedule` and deploy |

Only an owner can choose the backup job.

</details>

<details>
<summary>If the tab shows a schedule that you can change</summary>

It was made on this tab and still runs. Move it to the recipe:

1. Add the `schedule` to the `snapshot` block or the job, and deploy.
2. Press **Remove** under **Schedule** on the **Backups** tab. With both, it runs twice.
3. For a job, choose it under **Backup job**.

</details>

<details>
<summary>If stack data is refused or not saved</summary>

Brine sends the files of the last deploy, never newer ones. Deploy again if variables or secrets changed, the deploy failed or you recovered. Where approval is required, that deploy must have been approved.

A privileged service needs `saveWhile = "running"`. So does a service whose network another running service uses.

Scheduled copies and those saved before updates each have their own `keep` count.

</details>
