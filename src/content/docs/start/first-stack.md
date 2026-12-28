---
title: Your first stack
description: Go from an empty Brine to a running app that you can open in your browser.
---

In a few minutes you have Uptime Kuma running, an app that watches your sites and says when one is down.

You need [Brine installed](/start/install/) and port 3001 free on the server.

## Create the stack

1. Sign in. With no stacks yet, the first page asks **What do you want to run?**
2. Find **Uptime Kuma** in the list of apps and press it.
3. Keep port 3001 and press **Create**.

![The form of one app in the catalog](shot:catalog-app)

Brine saves the stack, opens its page and makes a plan. Nothing runs yet.

## Deploy it

1. Read the plan. It creates one container, one volume for the app's data and a network.
2. Press **Apply to** your server's name.
3. Wait. Brine pulls the image, starts the container and waits for its health check. This can take a few minutes.

The result reads **Deployed**.

![The result of a deploy with each container's outcome](shot:deploy-done)

## Open the app

Press the port `:3001` next to the stack's name. If it is not a link, or you reach Brine through a tunnel, type the server's address yourself, such as `http://192.168.1.10:3001`.

Create the first account in Uptime Kuma now. Anyone who can reach the port could do it before you.

## If it fails

- **A check failed**, such as a port that is taken. Nothing was changed. Fix the cause and press **Plan** again.
- **Deploy failed**. Open that line on **Overview** to see why. The [outcomes](/start/how-a-deploy-works/#read-the-result) say what is left on the server.

## Write your own

To run an image that is not in the list, press **New stack**, then **Write Pkl**. Give it a name, edit the file and press **Create**.

```pkl
amends "dill:schema@%VERSION%"

name = "web"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    ports { ["web"] { target = 80; published = 8081 } }
  }
}
```

This serves a welcome page on port 8081. The [recipes](/recipes/basics/) show volumes, health checks and more.
