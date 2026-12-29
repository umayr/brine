---
title: Run your first stack
description: Go from an empty Brine to a feed reader with its own database, open in your browser.
---

Run Miniflux, a feed reader with its own database, in a few minutes.

You need [Brine installed](/start/install/) and port 8083 free on the server.

## Deploy Miniflux

1. Sign in. With no stacks yet, Brine asks **What do you want to run?**
2. Press **Miniflux** in the list of apps.
3. Type an **Admin password** of at least 6 characters, and save it in your password manager.
4. Press **Create**. Nothing runs yet. Brine makes up the database's password itself.
5. Read the plan. It creates two containers, a volume for the data and a network.
6. Press **Apply to** your server's name.
7. Wait for **Deployed**. The database starts first, and Miniflux once the database is healthy.

![The form of one app in the catalog](shot:catalog-app)

## Open the app

1. Press the port `:8083` next to the stack's name.
2. Sign in as `admin`, with the password that you typed.
3. Add the address of a site you read.

If the port is not a link, or you use a tunnel, type the server's address yourself, such as `http://192.168.1.10:8083`.

## If it fails

| You see | Do |
|---|---|
| Brine cannot write passwords, because of systemd or a rootless engine | Take an app without one, such as **Uptime Kuma** |
| A check failed, such as a taken port | Nothing changed. Fix the cause and press **Plan** again |
| **Deploy failed** | Open that line on **Overview** to see why. Check [what is left on the server](/start/how-a-deploy-works/#read-the-result) |

## Run your own image

1. Press **New stack**, then **Write Pkl**.
2. Give it a name and edit the file.
3. Press **Create**, then apply the plan.

This file serves a welcome page on port 8081:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "web"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    ports { ["web"] { target = 80; published = 8081 } }
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
  }
}
```

Next, [see what a recipe can do](/start/showcase/), or learn to [write one](/recipes/basics/).
