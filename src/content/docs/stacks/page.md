---
title: The stack page
description: Read a stack's state, find its tabs and use its actions.
---

One page shows how a stack is doing and everything you can do with it.

## The top

The mark before the name shows the state. Press the name for the facts: **Target**, **Source**, **Engine**, when it was **Deployed** and by whom, and settings such as **Updates** and **Approval**. A link next to the name [opens the app](#the-link-to-the-app).

![The overview of a healthy stack with links to its apps](shot:stack-overview)

## Tabs

| Tab | What is there |
|---|---|
| **Overview** | The last deploy, what needs you, and the containers |
| **Compose** | The stack's files, with **Validate** and **Edit** |
| **Logs** | All containers together, or one of them |
| **Variables** | [Variables](/stacks/variables/) and [secrets](/stacks/secrets/) |
| **Files** | The [data](/stacks/data/) of the stack, when it can be browsed |
| **History** | Deploys and [versions of the files](/stacks/file-versions/) |
| **Backups** | [Daily backups](/backups/daily/) |

Each container's line shows its name, its image's version and what is wrong. Press it for the image, ports, health and restarts. It also has **Logs**, **Restart**, **Stop** and **Start**, which act on that service at once.

## States

The overview and the stack list say what is wrong in a few words.

| Word | Meaning |
|---|---|
| **crashed** | A container ended with an error |
| **killed** | A container was killed, which is as bad as a crash |
| **unhealthy** | It runs, but fails its health check |
| **restarting** | It keeps being restarted |
| **stopped** | It was stopped, or ended without an error |
| **not running** | The stack has no containers |
| **not deployed** | It has no containers, and nothing was ever sent |

## Actions

Unlike the buttons on a container's line, **Plan**, **Update**, **Restart**, **Stop** and **Start** here show you a review first.

| Button | Does |
|---|---|
| **Plan** | Shows what a [deploy](/stacks/deploy/) would change |
| **Update** | Pulls newer [images](/updates/images/), then plans |
| **Restart**, **Stop**, **Start** | Acts on containers that exist |
| **Run job** | Runs one of the stack's [jobs](/stacks/jobs/) |
| **Restore** | Puts [earlier files](/stacks/file-versions/) back, not data. Deploys nothing. Owner only, not for Git stacks |
| **Down** | Removes the containers. Keeps volumes, images, networks and files |
| **Teardown**, **Delete** | [Removes more](/stacks/remove/). Owner only |

A button that could do nothing is off and says why. An owner or a deployer can plan, apply and cancel.

## The link to the app

Say where an app answers with a label on its service. The next deploy recreates that container.

```pkl
amends "dill:schema@%VERSION%"

name = "photos"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    labels { ["brine.address"] = "https://photos.example.com" }
  }
}
```

It takes an `http` or `https` address, or a bare host name, which opens with `https`. An address with a user name or password is ignored.

Without the label, a stack that publishes one TCP port shows the port, such as `:8201`. It is a link only for a stack on Brine's own host, when you open Brine directly and the port is open to the address you used. It can say **only on this machine**.

## History

**History** lists each request and who started it. Open one for its steps, output and changes. A deploy that can be run again has a [**Go back**](/stacks/going-back/) button.
