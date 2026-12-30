---
title: Run a job
description: Run a one-off container, such as a database migration, on deploy or by button.
---

Run a container once, such as a database migration.

## Add a job

Add it under `jobs`, and name it in a service's hook:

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
    healthcheck { test { "pg_isready"; "-U"; "postgres" } }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
  }
  ["web"] {
    image = "nginx:1.29"
    healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
    hooks { beforeUp { ["migrate"] {} } }
  }
}
volumes { ["db"] {} }
```

Use a [secret](/stacks/secrets/) for a real password, and add `sql/schema.sql` to the [stack's files](/stacks/variables/#add-files-your-app-mounts).

## Choose when it runs

The hooks are `beforeUp`, `check`, `afterUp`, `beforeDown` and `afterDown`. `check` and the down hooks take a plain list: `beforeDown { "drain" }`.

| `trigger` | When it runs |
|---|---|
| `"eachDeployment"` (default) | When a hook's service is created or replaced |
| `"manual"` | Only when you ask |

## Check an update

A `check` job tests the app before an update counts:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
jobs {
  ["works"] {
    image = "docker.io/curlimages/curl:8.16.0"
    command { "curl"; "--fail"; "--retry"; "10"; "--retry-all-errors"; "http://app/" }
    timeout = 2.min
  }
}
services {
  ["app"] {
    image = "docker.io/library/nginx:1.29"
    healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
    hooks { check { "works" } }
  }
}
```

It runs when the service is created or replaced, after all services are ready. If it fails or its result is unknown, [rollback](/stacks/going-back/#keep-rollback-on) puts the old containers back. Without rollback, the new ones stay and the deploy fails.

A check must change nothing. It cannot be manual, be in another hook, or mount anything or have a device read-write. Its `afterJobs` can name only checks.

## Run it by hand

A deployed stack with jobs has the tab **Jobs**. It shows each job's last run, schedule and next time.

1. Press **Run now** on the job's line. It runs as last deployed, so deploy a new or changed job first. That restarts no container.
2. Press the job's name, then a run, to see its log.

**Stop** ends a job that runs or waits. Only an owner or a deployer can run or stop jobs. A deploy can [wait for a running job](/stacks/running-jobs/).

![The Jobs tab with a job and its last run open](shot:jobs)

The tab does not list runs inside a deploy. Find those in **History**. Set schedules on [**Backups**](/backups/daily/#set-the-schedule).

## Fix a failed job

**Needs attention** names a failed job and why, and an [alert](/automation/alerts/) can too. A run that you or a deploy stopped is not a failure.

For a run on **Jobs**, open it. For a job in a deploy, open that line in **History**.

| Result | Do |
|---|---|
| Failed | Fix it and run it again. **Run now** needs a deploy first to use changed files |
| Still running | Wait, or press **Stop**. In a deploy, stop the container on the host |
| Unknown in a deploy | The stack is blocked. Check what the job changed, press **Unblock**, then **Plan a retry** |
| Unknown on **Jobs** | Check what it changed, then press **Run now**. If Brine asks for a retry, press **Run job**, **Plan job**, **Plan a retry** |

A job waits until the services in its `dependsOn` are healthy. If one is stopped or unhealthy, the job does not start.

Jobs that run after a service do not run again if a deploy fails before them. Run them yourself.

<details>
<summary>A manual job stops a deploy</summary>

A manual job cannot be in `afterUp` or a down hook. In `beforeUp`, or another job's `afterJobs`, it must have succeeded for this version first. Otherwise the deploy is refused and changes nothing.

1. Press **Run job** beside the refusal. It uses the current files.
2. Choose the job and press **Plan job**.
3. Read the plan and apply.
4. When the job has succeeded, plan the deploy again.

A changed image, command or setting makes it count as not run.

</details>

<details>
<summary>Reach another stack or the host from a job</summary>

Declare the other stack's [network](/recipes/networks/), then join it. `host-gateway` is the host:

```pkl
networks { ["shared"] { ownership = "external"; engineName = "media_default" } }
jobs {
  ["audit"] {
    image = "docker.io/library/alpine:3.22"
    command { "wget"; "-qO-"; "http://web/" }
    trigger = "manual"
    networks { ["shared"] {} }
    extraHosts { new { hostname = "host.docker.internal"; address = "host-gateway" } }
  }
}
```

The job leaves its own stack's network. Add `["default"] {}` to `networks` to keep it.

</details>

<details>
<summary>Retry a job, or accept another exit code</summary>

Brine never retries an unknown job by itself. Set `attempts`, up to 5, to retry a failed one inside the same run. Set `successExitCodes` if another exit code means success.

</details>

<details>
<summary>More about jobs</summary>

Starting a job by hand shows in **History**, but is not a deploy. **Down** and **Teardown** remove job containers and the **Jobs** tab.

To use a job as a backup, see [Back up on a schedule](/backups/daily/#write-the-job). All settings are in [All fields](/recipes/fields/).

</details>
