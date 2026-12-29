---
title: Paste a Compose file
description: Paste a Compose file or Quadlet units in Brine and get a stack file to create.
---

Convert a Compose file into a stack file.

## Convert and create

:::caution
A wrong project name or folder can start a running app on empty data. Your data is still there: take the stack down and correct the file.
:::

1. Press **New stack**, then **Paste Compose**.
2. Paste or choose the file, and give the stack a **Name**.
3. Answer **Does it run now?**
4. Press **Convert**.
5. Read **Check before you create** and edit the file if needed.
6. Press **Create**.

| Answer | What happens to data |
|---|---|
| **No, it is new** | Volumes are new and empty, except those marked `external` |
| **Yes, under Compose or Portainer** | The stack uses the existing volumes and never creates or deletes them |

For a running app, give the **Project name**, which in Portainer is the stack's name. If the file mounts paths such as `./data`, also give the **Compose folder on the host**.

![A converted Compose file with its notes](shot:compose-convert)

| You see | Do |
|---|---|
| A question for an `env_file` | Paste or choose it, and press **Convert** again |
| **Not converted** | Fix each problem at its line. [Image builds](/dill/from-compose/) are one |

## Before you plan

- Set each `${VAR}` on the **Variables** tab. [Variables](/stacks/variables/) are not for passwords.
- A new stack keeps relative paths in its own folder. [Add the files](/stacks/variables/#add-files-your-app-mounts) that the app reads there.

## Move a running app

1. Back up its volumes and folders.
2. Press **Plan**, tick [**Take over**](/start/bring-in/#take-over) and apply.

Or remove the old containers in Compose or Portainer, **keeping the volumes**, then plan and apply.

## Paste Quadlet files

1. Paste or choose the `.container`, `.volume`, `.network` and `.pod` files together.
2. For running units, answer **Yes, under systemd** and give the **Quadlet folder on the host**.
3. Press **Convert**, then **Create**.
4. For running units, run the command on the new stack's page before you plan.

That command stops the units and moves their files away.
[Convert Quadlet units](/dill/from-quadlet/) lists what converts.

<details>
<summary>Your file has <code>secrets</code></summary>

Compose `secrets` are not converted. Remove them from the file and convert. Then declare each one in the stack file and give it to its service:

```pkl
amends "dill:schema@%VERSION%"

name = "notes"
services {
  ["web"] {
    image = "registry.example.com/notes:2.1"
    secrets { ["api-key"] {} }
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1:3000/ || exit 1" }
  }
}
secrets { "api-key" }
```

A secret's name takes lowercase letters, digits and `-`. The app reads `/run/secrets/api-key`.

Press **Set** for it under **Secrets** on the **Variables** tab, or the plan is refused. [Give an app a secret](/stacks/secrets/) covers other paths and users.

</details>
