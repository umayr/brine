---
title: Run your first stack
description: Go from an empty Brine to Uptime Kuma open in your browser.
---

Run Uptime Kuma, an app that watches your sites, in a few minutes.

You need [Brine installed](/start/install/) and port 3001 free on the server.

## Deploy Uptime Kuma

1. Sign in. With no stacks yet, Brine asks **What do you want to run?**
2. Press **Uptime Kuma** in the list of apps.
3. Keep port 3001 and press **Create**. Nothing runs yet.
4. Read the plan. It creates one container, one volume for the data and a network.
5. Press **Apply to** your server's name.
6. Wait for **Deployed**. This can take a few minutes.

![The form of one app in the catalog](shot:catalog-app)

## Open the app

:::danger
Anyone who can reach the port can create the first account. Create yours at once.
:::

1. Press the port `:3001` next to the stack's name.
2. Create the first account in Uptime Kuma.

If the port is not a link, or you use a tunnel, type the server's address yourself, such as `http://192.168.1.10:3001`.

## If it fails

| You see | Do |
|---|---|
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

[Write a recipe](/recipes/basics/) shows volumes and variables.
