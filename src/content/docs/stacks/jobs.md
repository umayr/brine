---
title: Jobs
description: Run a one-off container, such as a database migration, on deploy or when you press a button.
---

A job is a container that runs a command and stops, such as a database migration or a clean-up.

## Write a job

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
jobs {
  ["migrate"] {
    image = "postgres:17"
    command { "sh"; "-c"; "psql -v ON_ERROR_STOP=1 -f /sql/schema.sql" }
    environment { ["PGHOST"] = "db"; ["PGUSER"] = "postgres"; ["PGPASSWORD"] = "example-only" }
    dependsOn { "db" }
    timeout = 5.min
    mounts { ["/sql"] { bind = "./sql"; readOnly = true } }
  }
}
services {
  ["db"] {
    image = "postgres:17"
    environment { ["POSTGRES_PASSWORD"] = "example-only" }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
  }
  ["web"] {
    image = "nginx:1.29"
    hooks { beforeUp { ["migrate"] {} } }
  }
}
volumes { ["db"] {} }
```

Use a [secret](/stacks/secrets/) for a real password, and add `sql/schema.sql` to the stack's [files](/stacks/variables/#add-files-your-app-mounts).

## Choose when it runs

A service's `hooks` run a job around it: `beforeUp`, `afterUp`, `beforeDown` or `afterDown`. The two down hooks take a plain list: `beforeDown { "drain" }`.

| `trigger` | When it runs |
|---|---|
| `"eachDeployment"` (default) | When a hook's service is created or replaced |
| `"manual"` | Only when you ask |

A manual job cannot be in `afterUp` or in a down hook. In `beforeUp`, or in another job's `afterJobs`, it must have succeeded for this version first. Otherwise the deploy is refused and changes nothing.

## Run a job

On the stack's page, press **Run job**, choose it and press **Plan job**. Read the plan and apply. A job run shows in **History** but is not a deploy.

![A stack with a job and the result of its last run](shot:jobs)

## When a job fails

The result shows why, the exit code and the last 20 lines the job wrote. The host keeps the stopped container, named `dill-job-…`, so you can read more with `docker logs` or `podman logs`.

| Result | What to do |
|---|---|
| Failed | Fix it and run it again |
| Still running | Wait, or stop the container on the host |
| Unknown | The stack is blocked. Check what the job changed, press **Unblock**, then **Plan a retry** |

Brine never retries an unknown job by itself. To retry a failed one inside the same run, set `attempts`, up to 5. Set `successExitCodes` if another exit code means success.

## Good to know

- Jobs that run after a service do not run again if a deploy fails before them. Run them yourself.
- A changed image, command, environment or mount makes a manual job count as not run.
- Down and Teardown remove job containers and their records.

To use a job as your daily backup, see [Daily backups](/backups/daily/). All fields are in the [recipe fields](/recipes/fields/).
