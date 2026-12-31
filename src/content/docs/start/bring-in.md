---
title: Bring in running apps
description: Make stacks from apps that run under Compose, Portainer or docker run, and take them over.
---

Turn apps that already run into stacks, without their files.

You need to be the owner, on a host that [allows deploys](/hosts/settings/).

## Make the stack

:::caution
Environment values become [variables](/stacks/variables/), stored unencrypted and put in Brine's backups. Move passwords and keys to [secrets](/stacks/secrets/).
:::

1. Press **New stack**, then **Bring in 3 running** (your number differs). Or press **Bring in** on the app's line on **Containers**.
2. Untick the apps that you do not want and press **Review**.
3. Read what Brine cannot do and what it left out.
4. Choose whether the stacks **Update by itself** and **Roll back an automatic deploy that fails**. **Settings → General → Stacks made from running apps** sets what is ticked.
5. Press **Create**, or **Make 3 stacks** for several (20 at most).

![The review of an app to bring in, with its services and stack file](shot:bring-in)

Nothing on the host changes yet. Volumes and folders keep their names and paths. An app that has its stack is not offered again.

## Take over

:::danger
After a take-over, do not start the app from Compose or Portainer again. Never run `docker compose down -v` on it.
:::

1. Back up the app's volumes and folders.
2. On the stack's page, press **Plan**. It lists the old containers under **Already running**.
3. Tick **Take over**, read the plan and press **Apply to** your host.
4. Check the app and its data.

![A plan that names the old containers it takes over](shot:take-over)

Brine stops the old containers and starts new ones. If the new ones are not healthy, the old ones come back.

The old containers stay, stopped, with `.dill-taken-over` added to their names. When the app is proven, press **Remove** where the stack's page lists them.

<details>
<summary>You started the app with <code>docker run</code></summary>

**Bring in** does not list it. Write a Compose file instead, and [paste it](/start/from-compose/) as not running:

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

</details>

<details>
<summary>Take over only some services of an app</summary>

Review that app on its own and untick the services to leave. They keep running.

Remove the moved services from the old Compose file, or the next `docker compose up` starts them again.

</details>

<details>
<summary>Go back to the old containers</summary>

Press **Down** on the stack, which keeps the volumes. Then run this for each old container:

```sh
docker rename notes.dill-taken-over notes
docker update --restart unless-stopped notes   # or the policy it had
docker start notes
```

</details>

<details>
<summary><strong>Take over</strong> is refused</summary>

The plan says why for each container. A container that systemd or Quadlet runs cannot be taken over. Brine shows the command that disables a unit. For Quadlet, [paste the files](/start/from-compose/#paste-quadlet-files).

</details>
