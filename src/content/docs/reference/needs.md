---
title: What Brine needs
description: Memory, disk and ports for Brine and its agents, and every address that Brine connects to.
tableOfContents: false
---

Check that your server has room, and what Brine talks to.

## Memory and disk

Your apps need their own on top of this.

| | Memory | Disk |
|---|---|---|
| Brine, with one or two stacks | About 100 MB | 550 MB for the image |
| Brine, with 20 stacks on three hosts | 170 MB, at times 300 MB | The same, and about 50 MB of data |
| The agent on another host | 30 MB, at times 70 MB | 550 MB for the image |

These are measurements of release 0.46.1, not limits. A check by a [coding agent](/automation/coding-agents/) can need more for a moment. Brine runs on `amd64` and `arm64`.

With less than 2 GiB free on the engine's disk, deploys are refused. Change that in [a host's settings](/hosts/settings/).

## Ports

Brine listens on one port, 8080. An agent opens none: it connects to Brine.

## What Brine connects to

Brine sends no usage data, and does not look for new versions of itself.

| Where | When |
|---|---|
| The registries of your images | On a deploy, about every six hours for updates, and once a day for later versions |
| Your Git servers | When you add a [repository](/stacks/git/) or a [catalog](/stacks/catalog/) from one |
| Your alert services, such as ntfy | When an [alert](/automation/alerts/) goes out |
| Addresses of your [webhooks](/automation/webhooks/) | When something they watch happens |
| Your sign-in provider | When you [set one up](/access/provider/) |
| Vault or Infisical | When a stack uses [one of them](/reference/secret-stores/) |

Each host's agent asks the registries itself. It also connects to Brine, and to Brine's registry when it upgrades itself.

Brine's own catalog comes with it and needs no internet. The images of its apps do.
