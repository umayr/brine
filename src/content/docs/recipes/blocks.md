---
title: Use ready-made parts
description: Start from a ready-made PostgreSQL, Redis or web stack, insert building blocks and add backups.
---

Start from parts of a recipe that are already written.

| You want | Use |
|---|---|
| A whole new stack | A ready-made stack in **New stack** |
| A piece for a recipe you edit | **Insert block** |
| Backups to another machine | The restic or rclone blocks |

## Start a ready-made stack

1. In **New stack**, pick **PostgreSQL**, **Redis** or **Web service** among the [apps](/stacks/catalog/).
2. Fill in the form and press **Create**.
3. For PostgreSQL or Redis, press **Set** in the line **1 secret missing**. The Redis password must be one line.
4. Press **Plan**, check the changes, then press **Apply to …**.

![New stack, with the ways to start](shot:new-stack)

| Stack | Port on the host | Data |
|---|---|---|
| PostgreSQL | 5432 | volume `pgdata` |
| Redis | 6379 | volume `redisdata` |
| Web service | 8081 | none |

The ports listen on `127.0.0.1` only. To reach one from another machine, change `hostIp` in `main.pkl`.

## Insert a block

Only an owner has building blocks.

1. In the editor, put the cursor where the piece belongs.
2. Press **Insert block** and pick one.

| Block | Put the cursor |
|---|---|
| **Simple Web Service**, **PostgreSQL Database**, **Redis Cache** | Inside `services` |
| **Health Check**, **Resource Limits**, **Traefik Labels** | Inside one service |

For PostgreSQL or Redis, also declare what the block uses beside `services`:

```pkl
volumes { ["pgdata"] {} } // Redis: ["redisdata"]
secrets { "postgres-password" } // PostgreSQL only
```

Then [give the secret its value](/stacks/secrets/#type-its-value).

## Add backups

`dill:helpers` gives you the snapshot settings and the jobs. Write only where the data is:

```pkl
import "dill:helpers" as dill

local offsite = (dill.restic) {
  name = "notes"
  address = "rest:http://nas:8000/notes"
  mounts { ["/data"] { volume = "data" } }
}
```

These need a rootful engine. Follow [Send backups to another machine](/backups/offsite/) for the whole recipe.

<details>
<summary>Before you apply a ready-made stack</summary>

The form changes the port and data names. The files are `main.pkl` and `inputs.pkl`, both yours to edit. Nothing is deployed until you apply.

The web service has no health check, so [add one](/recipes/services/#check-its-health). If a volume such as `<stack>_pgdata` exists already, the first deploy asks before it uses it.

</details>

<details>
<summary>Keep your own block</summary>

In the editor, press **Insert block → New building block**. Fill in **Name**, **Category**, **Description** and **Pkl fragment**, then press **Create**.

A block is a copy: changing it later changes no stack. For one definition that many stacks follow, [share a file](/recipes/sharing/). A deleted starter block does not come back.

</details>
