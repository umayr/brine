---
title: What Brine is
description: A web page that runs your container stacks, shows what a deploy will change and says what really happened.
---

Brine runs the apps on your servers from a web page. It shows what a change will do before it does it.

![The dashboard with two hosts, their stacks and what needs a look](shot:dashboard)

An app is a **stack**: its containers, volumes and networks, in one file. You press **Plan**, read what will change, and apply it.

## What you get

| When | Brine |
|---|---|
| You write | Refuses a wrong value or a port used twice. [Why Pkl](/start/why-pkl/) |
| You deploy | Shows a plan first. Nothing runs until you apply it |
| A deploy fails | Puts the old containers back, where it can |
| The result is not known | Says **unknown** and waits for you |
| You change your mind | [Goes back](/stacks/going-back/) to an earlier deploy |

It works with Docker or Podman, on one machine or [several](/hosts/add/). It needs no database.

## Do not use it if

:::caution
Brine is experimental. Try it on something you can afford to lose, and keep your own backups.
:::

- you want to keep your Compose files. Brine converts them once.
- you build images, or run Swarm or Kubernetes.
- you need software that has been proven for years.

[Compare it with other tools](/start/compare/).

## Start

1. [Install Brine](/start/install/).
2. [Run your first stack](/start/first-stack/), or [bring in the apps you run already](/start/bring-in/).
