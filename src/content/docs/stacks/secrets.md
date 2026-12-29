---
title: Give an app a secret
description: Give an app passwords as files or variables, typed in Brine or read from Vault or Infisical.
---

Give an app a password without writing it in the recipe.

You need rootful Docker or Podman without user-namespace remapping, and a stack name of lower-case letters, digits and `-`, starting with a letter.

:::caution
Secret files are unencrypted on the host's disk, and root can read them. Keep `/var/lib/dill/secrets` out of your backups.
:::

## Ask for a secret

Declare it and give it to a service. The app reads it from `/run/secrets/`:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
secrets { "db-password" }
services {
  ["db"] {
    image = "postgres:17"
    secrets { ["db-password"] {} }
    healthcheck { test { "pg_isready"; "-U"; "postgres" } }
    environment { ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db-password" }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
  }
}
volumes { ["db"] {} }
```

## Type its value

Typing and binding need sign-in to be on. Use HTTPS, or the value crosses your network unencrypted.

1. Open the **Variables** tab and find **Secrets**.
2. Press **Set**, type the value and press **Save value**. Shift+Enter makes a new line.
3. Press **Plan** and apply.

![The Secrets panel of a stack, one set and one missing](shot:secrets)

Brine never keeps or shows the value. If the file is gone or the stack moves hosts, type it again. If Brine does not know whether it was written, set it again.

## Read it from Vault or Infisical

1. [Connect Vault or Infisical](/reference/secret-stores/) once.
2. In **Secrets** on the stack, press **Bind**. For a typed secret, remove its value first.
3. Choose the connection and give the path and property (Vault) or folder and key (Infisical).
4. Press **Save binding**.

Brine reads the value before each plan, deploy, start and restart. If it cannot, nothing happens. After you change it in the store, plan and apply.

## Fix a secret error

| Message | Fix |
|---|---|
| `missing` | Set the value, or create the file |
| `owner_mismatch`, `mode_mismatch` | Match the grant's `uid`, `gid` and `mode` |
| `unsafe_mode` | Remove write access for group and others |

<details>
<summary>The app cannot read the file, or wants a variable</summary>

The file belongs to root with mode `0400`. If the app runs as another user, set `uid` and `gid` in the grant.

Some apps read a password only from a variable:

```pkl
secrets { ["db-password"] { variable = "DB_PASSWORD" } }
```

The value stays out of the container's settings. `docker exec` and health checks do not see the variable, so a health check must read the file.

</details>

<details>
<summary>Write the file yourself, with Vault Agent or another tool</summary>

Put it at `/var/lib/dill/secrets/STACK/NAME`. Do not bind that name too.

It must be a normal file of 1 to 65536 bytes, with the grant's owner and mode, and no write access for others.

</details>

<details>
<summary>Remove the secret files</summary>

Removing a binding or a typed value deletes its file at the next operation. Deleting a stack keeps the files, unless you tick **Also delete the secret files Brine wrote there**.

</details>

<details>
<summary>Keep the files in memory, or in another folder</summary>

The [flag](/reference/flags/) `--secrets-dir` moves the folder on Brine's host. In a container, mount it at the same path inside.

A folder under `/run` stays in memory. After a reboot, apps stay stopped until the files are written again and you start them.

</details>
