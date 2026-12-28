---
title: Secrets
description: Give an app its passwords as files or variables, typed in Brine or read from Vault or Infisical.
---

Give an app a password or key without writing it in the recipe.

A secret is a file on the host that runs the app. Secrets need a rootful Docker or Podman without user-namespace remapping, and sign-in turned on to type or bind them. The stack's name must be lower-case letters, digits and `-`, starting with a letter.

:::caution
Secret files are on the host's disk without encryption, so apps can start after a reboot. Root can read them, so keep `/var/lib/dill/secrets` out of your backups.
:::

## Ask for a secret

Declare it, then grant it to a service. The app reads it as a file under `/run/secrets/`:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "notes"
secrets { "db-password" }
services {
  ["db"] {
    image = "postgres:17"
    secrets { ["db-password"] {} }
    environment { ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db-password" }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
  }
}
volumes { ["db"] {} }
```

The file belongs to root with mode `0400`. If the app runs as another user, set `uid` and `gid` in the grant.

Some apps read a password only from a variable:

```pkl
secrets { ["db-password"] { variable = "DB_PASSWORD" } }
```

The value stays out of the container's settings. `docker exec` and health checks do not see the variable, so a health check must read the file.

## Give it a value

The stack's page shows **1 secret missing**, or more, with a **Set** button. Open the **Variables** tab and find **Secrets**.

![The Secrets panel of a stack, one set and one missing](shot:secrets)

### Type it

Press **Set**, type the value and press **Save value**. Shift+Enter makes a new line. Use HTTPS, or the value crosses your network unencrypted.

Brine writes the file at once and never keeps or shows the value. Then press **Plan** and apply, so that services read it.

Brine cannot write it again. If the file is gone or the stack moves to another host, type it again. If Brine says it does not know whether it was written, set it again.

### Read it from Vault or Infisical

You connect the store with a file on Brine's machine, not on the **Settings → Secrets** page:

```json title="/etc/brine/providers.json"
{"version": 1, "providers": {"version": 1, "connections": {
  "vault": {"vault": {
    "endpoint": "https://vault.example.com:8200",
    "mount": "kv",
    "pathPrefix": "brine",
    "tokenFile": {"path": "/etc/brine/vault-token"}
  }}
}}}
```

For Infisical, use `"infisical"` with `endpoint`, `projectId`, `environment`, `folder`, `clientIdFile` and `clientSecretFile`.

1. Make both files owned by Brine's user, with mode `0600`.
2. Start Brine with `--secret-providers /etc/brine/providers.json`. A container also needs both files mounted.
3. In **Secrets** on the stack, press **Bind**. Choose the connection, give the path and property (Vault) or folder and key (Infisical), and press **Save binding**.

![Binding a secret to a provider or typing its value](shot:secret-bind)

Brine reads the value and writes the file before each plan, deploy, start and restart. If it cannot, nothing happens and the message names the secret. To change the value, change it in the store, then **Plan** and apply.

To switch a typed secret to a bound one, remove the typed value first.

### Write the file yourself

Put a file at `/var/lib/dill/secrets/STACK/NAME` with a tool such as Vault Agent or Infisical Agent. Do not bind that name too. It must be a normal file of 1 to 65536 bytes with the grant's owner and mode, and no write access for others.

## When a deploy says a secret is wrong

| Message | Fix |
|---|---|
| `missing` | Set the value, or create the file |
| `owner_mismatch`, `mode_mismatch` | Match the grant's `uid`, `gid` and `mode` |
| `unsafe_mode` | Remove write access for group and others |

## Remove the files

Removing a binding or a typed value deletes its file at the next operation. Deleting a stack keeps the files unless you tick **Also delete the secret files Brine wrote there**.

## Keep the files in memory

The [flag](/reference/flags/) `--secrets-dir` moves the folder on Brine's host. In a container, mount it at the same path inside. A folder under `/run` stays in memory: after a reboot, apps stay stopped until the files are written again and you start them.
