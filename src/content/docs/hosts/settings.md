---
title: Host settings and upgrades
description: Rename a host, change what it allows, set limits for apps, upgrade its agent or remove it.
---

Open **Hosts**, then a host. Its page shows live charts and, under **Settings**,
what an owner can change.

![One host's page with its settings](shot:host-page)

## The list of hosts

**Hosts** lists Brine's own machine first, then the others, with CPU, memory and
disk. A host that does not answer, is refused or has a disk 90 % full says so
beside its name. With several hosts, the dashboard, **Stacks**, **Containers**
and **Hosts** can show one only.

## Name

Type a new **Name** and press **Rename**. Nothing is redeployed. Stack addresses
use the name, as in `/stacks/nas/photos`, so old links and scripts stop working.
`local` in an address always means Brine's own host.

## Access, console and engine

Press **Change** beside **Access**, choose, then run the new command on the host.
It replaces the agent and keeps the host's identity. Less access applies at once,
more access when Brine accepts the command.

To change the engine, first run the removal command that the dialog shows.
Between rootful and rootless Podman the host joins as a new host: move your
stacks to it, then remove the old one.

On Brine's own host, **Console** is a plain switch.

## Limits for apps without their own

One app without a memory limit can take down a whole host. Set defaults under
**Settings → Reliability**, one set for all hosts:

| Setting | Meaning |
|---|---|
| **Memory limit** | 5 to 95 percent of the host's memory, per container. Off at first |
| **Process limit** | Processes per container. Off at first |
| **Log file size**, **Log files kept** | Log rotation, in MiB. Off at first. Podman keeps one file |
| **Free disk before a deploy** | GiB. 2 at first, 0 checks nothing. Blocks pulls and deploys |

A recipe's own value wins. Running containers change only at their next deploy,
where **Plan** marks each change *host default*.

## Upgrades

Brine and its agents must run the same version. After you
[upgrade Brine](/reference/upgrade/), it replaces the agents one host at a time.
Until then a host shows **refused**: its apps keep running, but Brine reads and
deploys nothing there.

**Settings → Updates → Upgrade agents by themselves** is on at first. A host
allows it if it has deploy access, or if you ticked **Upgrade by itself** when you
added it. Brine tries 1, 5 and 15 minutes after a failure, then waits for you.
Press **Upgrade** or **Retry** under **Agent**, or run the command shown there.

Agents run by Compose, systemd or Quadlet, without a container, with `--rm`, or
without mounted folders are not replaced. Put the new image there yourself, and
keep `/var/lib/brine-agent` (rootless: `~/brine-agent`), which holds the key.

## Remove a host

Press **Remove host** and type its name. Brine forgets the host and its key. The
agent and all containers there keep running. To remove the agent too:

```sh
docker stop -t 200 brine-agent && docker rm brine-agent
```

Use `podman` instead on a Podman host.

Stacks on a removed host can only be moved or forgotten. When a host cannot be
reached, the stack's page offers **Move to another host**, which keeps the files,
and **Forget this stack**, which deletes only Brine's record.

A request with no answer blocks both until you remove the host. Moving turns Git auto-deploy off, so
save triggers and backups again.

:::caution
Neither sends anything to the old host. Its containers may still run, so ports,
names or data can be in use twice.
:::

To move a stack while both hosts work, see [Move a stack](/stacks/move/).
