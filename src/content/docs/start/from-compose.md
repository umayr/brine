---
title: From a Compose file
description: Paste a Compose file or Quadlet units in Brine and get a stack file to read and create.
---

Brine converts a Compose file into a stack file once. From then on you edit the stack file.

## Convert

1. Press **New stack**, then **Paste Compose**.
2. Paste the file, or choose it. It can be up to 1 MiB.
3. Give the stack a **Name**.
4. Answer **Does it run now?**
5. Press **Convert**.

| Answer | What happens to data |
|---|---|
| **No, it is new** | Volumes are new and empty, except those marked `external` |
| **Yes, under Compose or Portainer** | The stack uses the existing volumes and never creates or deletes them |

For an app that runs, give the **Project name**, which in Portainer is the stack's name. If the file mounts relative paths such as `./data`, also give the **Compose folder on the host**.

:::caution
A wrong folder or project name can start the app on empty data. If that happens, your data is still where it was: take the stack down and correct the file.
:::

If the file reads `env_file`, Brine asks for each one. Paste or choose it and press **Convert** again.

## Read the result and create

Read **Check before you create**, then edit the stack file below if you need to. Press **Create**.

![A converted Compose file with its notes](shot:compose-convert)

If it says **Not converted**, each problem has its line and what to do. Nothing was stored. Image builds, for one, are [not converted](/dill/from-compose/).

`${VAR}` becomes a [variable](/stacks/variables/). Set those on the **Variables** tab before you plan. Variables are not for passwords.

A new stack keeps relative paths inside its own folder. [Add the files](/stacks/variables/#add-files-your-app-mounts) that the app reads from there.

## Move a running app

Back up its volumes and folders first. Then choose one:

- Press **Plan** and tick [**Take over**](/start/bring-in/#take-over).
- Or remove the old containers in Compose or Portainer, **keeping the volumes**, then **Plan** and apply.

## Secrets

Compose `secrets` are not converted. Remove them from the file, convert, then declare each one in the stack file and give it to its service:

```pkl
amends "dill:schema@%VERSION%"

name = "notes"
services {
  ["web"] {
    image = "registry.example.com/notes:2.1"
    secrets { ["api-key"] {} }
  }
}
secrets { "api-key" }
```

A secret's name takes lowercase letters, digits and `-`. Press **Set** for it under **Secrets** on the **Variables** tab, or the plan is refused. The app reads `/run/secrets/api-key`. [Secrets](/stacks/secrets/) covers other paths and users.

## Quadlet files

Paste or choose the `.container`, `.volume`, `.network` and `.pod` files together, in the same box. For units that run, answer **Yes, under systemd** and give the **Quadlet folder on the host**.

The new stack's page shows a command that stops the units and moves their files away. Run it on the host before you plan. [From Quadlet](/dill/from-quadlet/) lists what converts.
