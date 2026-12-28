---
title: What Brine is
description: A web page that runs your container stacks, shows what a deploy will change and says what really happened.
---

Brine runs the apps on your server from a web page, and shows you what a change will do before it does it. It works with Docker or Podman, on one machine or several.

An app is a **stack**: its containers, volumes and networks, written in one file. The file is in [Pkl](https://pkl-lang.org), a configuration language with types, instead of YAML.

![The dashboard with two hosts, their stacks and what needs a look](shot:dashboard)

## What you get

| Moment | What Brine does |
|---|---|
| While you write | Refuses a misspelled setting, a wrong value or a port used twice |
| Before a deploy | Shows a plan of what changes. Nothing runs until you apply it |
| When a deploy fails | Puts the old containers back, where it can. Data stays as it is |
| When the result is not known | Says **unknown** and waits for you. It does not guess or retry |
| Later | Runs an earlier deploy again with **Go back**, and tells you when a host was changed outside Brine |

You do not have to write every file yourself. Pick an app from the [catalog](/stacks/catalog/), [paste a Compose file](/start/from-compose/), or [bring in apps that run already](/start/bring-in/).

## Who it is for

Brine is for you if you run services at home or on a few servers, and you want to know what an update will do before it takes something down.

There is no database to run. [Other hosts](/hosts/add/) connect out to Brine, so they open no port.

## When not to use it

:::caution
Brine is experimental: one release may break what the last one did. Try it on something you can afford to lose, and keep your own backups.
:::

- You want to keep your Compose files. Brine converts them once and does not run them.
- You need to build images, or you need Swarm or Kubernetes.
- You need software that has been proven over a long time.

[Install Brine](/start/install/) when you are ready.
