---
title: Bring in running apps
description: Make stacks from apps that already run under Compose, Portainer or docker run, and take them over.
---

Turn apps that run already into stacks, without their files and without losing their data.

For an app under Compose or Portainer, Brine writes the stack file from its containers. You need to be the owner, on a host that [allows deploys](/hosts/settings/).

## Make the stack

1. Press **New stack**, then **Bring in 3 running** (your own number). Or press **Bring in** on the app's line on **Containers**.
2. Untick the apps that you do not want and press **Review**.
3. Read what Brine lists for each one. It says what it cannot do and what it left out.
4. Press **Create** for one app, or **Make 3 stacks** for several (20 at most).

![The running apps of a host with a few ticked](shot:bring-in)

Nothing on the host changes yet. Volumes and folders keep their names and paths.

:::caution
Environment values become [variables](/stacks/variables/), which Brine stores unencrypted and puts in its backups. Move passwords and keys to [secrets](/stacks/secrets/).
:::

## Take over

1. Back up the app's volumes and folders.
2. On the stack's page, press **Plan**. It lists the old containers under **Already running**.
3. Tick **Take over**, read the plan and press **Apply to** your host.
4. Check the app and its data.

![A plan that names the old containers it takes over](shot:take-over)

Brine stops the old containers and starts the new ones. If those are not healthy, the old ones come back.

The old containers stay, stopped, with `.dill-taken-over` added to their names. Once the app is proven, press **Remove** where the stack's page lists them. Do not start the app again from Compose or Portainer, and never run `docker compose down -v` on it.

## Apps started with docker run

**Bring in** does not list them. Write a Compose file instead, and [paste it](/start/from-compose/) as not running:

```yaml title="compose.yaml"
services:
  notes:
    image: registry.example.com/notes:2.1
    container_name: notes
    ports:
      - "8201:80"
    volumes:
      - notes-data:/data
volumes:
  notes-data:
    external: true
```

Use the old container's name, its volumes' names marked `external`, and the same paths inside the container. The plan then offers **Take over**. It cannot take over a container started with `--rm`.

## One part of an app

Review one app on its own and untick the services that you want to leave. They keep running. Remove the moved services from the old Compose file, or the next `docker compose up` starts them again.

## Return to the old containers

Press **Down** on the stack, which keeps the volumes. Then for each old container:

```sh
docker rename notes.dill-taken-over notes
docker update --restart unless-stopped notes   # or the policy it had
docker start notes
```

## When Take over is refused

The plan says why for each container. A container that systemd or Quadlet runs cannot be taken over. Brine shows the command that disables a unit. For Quadlet, [paste the files](/start/from-compose/#quadlet-files).
