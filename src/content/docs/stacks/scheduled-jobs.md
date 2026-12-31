---
title: Run a job on a schedule
description: Have Brine start a container every night, every week or every few minutes, and tell you if it did not.
---

Have Brine start a job at set times, such as every night.

## Add the schedule

1. Give a manual [job](/stacks/jobs/) a `schedule`:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   name = "notes"
   services {
     ["web"] { image = "nginx:1.29" }
   }
   jobs {
     ["check-links"] {
       image = "docker.io/curlimages/curl:8.16.0"
       command { "curl"; "--fail"; "--silent"; "--output"; "/dev/null"; "http://web/" }
       trigger = "manual"
       dependsOn { "web" }
       timeout = 10.min
       schedule { at = "07:40" }
     }
   }
   ```

2. Deploy. That restarts no container.
3. Open the **Jobs** tab. The job's line shows its next time.

| Write | It runs |
|---|---|
| `at = "07:40"` | Every day |
| `at = "09:00"; day = "sunday"` | Every week |
| `every = 30.min` | Every half hour, counted from midnight |
| `every = 6.h; at = "02:15"` | Every six hours, counted from 02:15 |

`every` takes 15 or 30 minutes, or 1, 2, 3, 4, 6 or 12 hours.

:::caution
Do not also set the job on the **Backups** tab. It would run twice.
:::

## Set the time zone

Open **Settings → Reliability** and type a name such as `Europe/Berlin` under **Time zone**. Leave it empty to use `TZ` of Brine's container, or UTC. Only an owner signed in with a browser can change it.

For one job, add `zone = "Europe/Berlin"` to its `schedule`.

## Pause it

Press **Pause** on the job's line, and **Resume** to go on. Times that pass meanwhile do not run later. **Run now** still works.

## Save data at set times

A service's [`snapshot` block](/backups/data/) takes the same `schedule`. Its line on the **Jobs** tab is called **Save**.

## If a time was missed

The line says **missed**, when and why. **Needs attention** shows it too, and an [alert](/automation/alerts/) can tell you.

| You see | Do |
|---|---|
| **Brine was not running** | Press **Run now** if you need the run |
| **the host is not connected** | [Check the host](/hosts/add/), then press **Run now** |
| Another reason | Fix it, then press **Run now** |

A job can start up to an hour late, or until its next time if that is sooner. If the last run still goes, Brine leaves the new time out.
