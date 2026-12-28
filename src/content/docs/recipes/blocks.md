---
title: Ready-made stacks and blocks
description: Start from a ready-made PostgreSQL, Redis or web stack, keep your own snippets, and use the backup blocks.
---

Start from parts of a recipe that are already written.

| You want | Use |
|---|---|
| A whole new stack | A ready-made stack in **New stack** |
| A snippet in a recipe you edit | **Insert block** |
| Backups to another machine | The restic or rclone blocks |

## Ready-made stacks

**PostgreSQL**, **Redis** and **Web service** are in **New stack**, among the
[apps](/stacks/catalog/).

![New stack, with the ways to start](shot:new-stack)

1. Pick one and fill in the short form, then press **Create**.
2. PostgreSQL and Redis need a password. In the line **1 secret missing** on the stack's
   page, press **Set**. The Redis password must be one line.
3. Press **Plan**, check the changes, then press **Apply to …**.

| Stack | Port on the host | Data |
|---|---|---|
| PostgreSQL | 5432 | volume `pgdata` |
| Redis | 6379 | volume `redisdata` |
| Web service | 8081 | none |

You can change these in the form. The files are `main.pkl` and `inputs.pkl`, and you can
edit both. Nothing is deployed until you apply.

The ports listen on `127.0.0.1` only. To reach one from another machine, change `hostIp`
in `main.pkl`. The web service has no health check, so
[add one](/recipes/services/#health-check).

If a volume such as `<stack>_pgdata` is already there, the first deploy asks before it
uses it.

## Building blocks

A building block is a piece of a recipe that you keep. Only an owner has them. In the
editor, put the cursor where the piece belongs, press **Insert block** and pick one:

| Block | Put the cursor |
|---|---|
| **Simple Web Service**, **PostgreSQL Database**, **Redis Cache** | inside `services` |
| **Health Check**, **Resource Limits**, **Traefik Labels** | inside one service |

To make one, open **Building blocks**, press **New**, fill in **Name**, **Category**,
**Description** and **Pkl fragment**, then press **Create**.

Brine starts you with the six above. A deleted one does not come back.

A block is a copy. Changing it later changes no stack. For one definition that many
stacks follow, [share a file](/recipes/sharing/).

:::caution
The **PostgreSQL Database** block holds the password `changeme`. Use a
[secret](/stacks/secrets/) before you deploy it.
:::

The PostgreSQL and Redis blocks also need their volume declared, beside `services`:

```pkl
volumes { ["pgdata"] {} } // Redis: ["redisdata"]
```

## Backup blocks

`dill:helpers` has blocks for restic and rclone. They give you the snapshot settings and
the jobs, so you write only where the data is:

```pkl
import "dill:helpers" as dill

local offsite = (dill.restic) {
  name = "notes"
  address = "rest:http://nas:8000/notes"
  mounts { ["/data"] { volume = "data" } }
}
```

They need a rootful engine. [Send backups to another machine](/backups/offsite/) has the
whole recipe, the secrets and the first run.
