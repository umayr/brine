---
title: Use the stack page
description: Read a stack's state, act on it and open its app.
---

See how a stack is doing, and act on it.

![The overview of a healthy stack with links to its apps](shot:stack-overview)

## Read the state

Press the stack's name for its host, source, last deploy and settings. Press a container's line for its image, ports, health and restarts. The overview and stack list use these words:

| Word | Meaning |
|---|---|
| **crashed** | A container ended with an error |
| **killed** | A container was killed, which is as bad as a crash |
| **unhealthy** | It runs, but fails its health check |
| **restarting** | It keeps being restarted |
| **stopped** | It was stopped, or ended without an error |
| **not running** | The stack has no containers |
| **not deployed** | It has no containers, and nothing was ever sent |

## Act on the stack

At the top, **Plan**, **Update**, **Restart**, **Stop** and **Start** show a review first. **Restart**, **Stop** and **Start** on a container's line act at once. An owner or a deployer can plan, apply and cancel.

| Button | Does |
|---|---|
| **Plan** | Shows what a [deploy](/stacks/deploy/) would change |
| **Update** | Pulls newer [images](/updates/images/), then plans |
| **Restart**, **Stop**, **Start** | Acts on containers that exist |
| **Restore** | Puts [earlier files](/stacks/file-versions/) back, not data. Deploys nothing. Needs an owner or **Edit**, not for Git stacks |
| **Down** | Removes the containers. Keeps volumes, images, networks and files |
| **Teardown**, **Delete** | [Removes more](/stacks/remove/). Owner only |

Brine refuses to stop, restart, take down, tear down, save or move its own stack. The same holds for a stack that runs a host's agent. A deploy that would replace that container is refused too: [run it on the host](/reference/upgrade/#when-brine-or-an-agent-runs-in-a-stack).

## Open the app

A stack that publishes one TCP port shows it, such as `:8201`. To link your own address, add a label to the service and deploy. The deploy recreates that container.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
    labels { ["brine.address"] = "https://photos.example.com" }
  }
}
```

<details>
<summary>The port is not a link, or the label is ignored</summary>

The port is a link only for a stack on Brine's own host, when you open Brine directly. The port must be open to the address you used. It can say **only on this machine**.

The label takes an `http` or `https` address, or a bare host name, which opens with `https`. An address with a user name or password is ignored.

</details>

<details>
<summary>Find a tab</summary>

| Tab | What is there |
|---|---|
| **Overview** | The last deploy, what needs you, and the containers |
| **Compose** | The stack's files, with **Validate** and [**Edit**](/stacks/editor/). `+2 −2` is what changed since the last deploy. **Used by** opens the container that uses the file |
| **Logs** | All containers together, or one of them |
| **Jobs** | [Jobs](/stacks/jobs/#run-it-by-hand), only for a stack that has them |
| **Variables** | [Variables](/stacks/variables/) and [secrets](/stacks/secrets/) |
| **Files** | The [data](/stacks/data/) of the stack, when it can be browsed |
| **History** | Each request, who started it, its steps and output, [**Go back**](/stacks/going-back/) and [file versions](/stacks/file-versions/) |
| **Backups** | [Scheduled backups](/backups/daily/) |

</details>
