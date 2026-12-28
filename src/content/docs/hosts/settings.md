---
title: Host settings and upgrades
description: Rename a host, change what it allows, set limits for apps, upgrade its agent or remove it.
---

Open **Hosts**, then a host, to see its live charts. Under **Settings**, an owner
can change the host.

![One host's page with its settings](shot:host-page)

In the list, a host that does not answer, is refused or has a disk 90 % full says
so beside its name.

## Name

Type a new **Name** and press **Rename**. Nothing is redeployed. Addresses of
stacks use the name, as in `/stacks/nas/photos`, so old links and scripts stop
working.

## Access, console and engine

For Brine's own host, **Console** is a switch. For another host, press **Change**
beside **Access**, choose, then run the new command on that host. It replaces the
agent and keeps the host's identity. Less access applies at once, more access
when Brine accepts the command.

:::caution
Changing the engine moves no containers or data: the new engine starts empty, and
Brine stops listing the old one's snapshots. Move your data first.
:::

- Between Docker and Podman, Brine cannot move data:
  [move it by hand](/stacks/move-by-hand/).
- Between rootful and rootless Podman, add the second one as a new host with
  another name. [Move each stack with its data](/stacks/move/), then remove the
  old host.

If you change the engine in the dialog, first run the removal command that it
shows, then the new command.

## Limits for apps without their own

One app without a memory limit can take down a whole host. Set defaults under
**Settings → Reliability**. They are the same for all hosts.

| Setting | Meaning |
|---|---|
| **Memory limit** | 5 to 95 percent of the host's memory, per container. Off at first |
| **Process limit** | Processes per container. Off at first |
| **Log file size**, **Log files kept** | Rotate logs at a size in MiB. Off at first. Podman keeps one file |
| **Free disk before a deploy** | GiB. 2 at first, 0 checks nothing. With less free, pulls and deploys are refused |

A recipe's own value wins. Running containers change only at their next deploy,
where **Plan** marks each change *host default*.

## Upgrades

Brine and its agents must run the same version. After you
[upgrade Brine](/reference/upgrade/), it replaces the agents one host at a time.
Until then a host shows **refused**: its apps keep running, but Brine reads and
deploys nothing there.

Brine does this by itself when both are true:

- **Settings → Updates → Upgrade agents by themselves** is on, as it is at first.
- The host has deploy access, or you ticked **Upgrade by itself** when you added
  it.

After a failure it tries again after 1, 5 and 15 minutes, then waits for you.
Press **Upgrade** or **Retry** under **Agent**, or run the command shown there.

Brine does not replace an agent that runs without a container, under Compose,
systemd or Quadlet, with `--rm`, or without mounted folders. Put the new version
there yourself, and keep the agent's folder, which holds its key:
`/var/lib/brine-agent`, or `~/brine-agent` for rootless Podman.

## Remove a host

Press **Remove host** and type its name. Brine forgets the host and its key. The
agent and all containers there keep running. To remove the agent too, run this on
the host, with `podman` instead of `docker` on a Podman host:

```sh
docker stop -t 200 brine-agent && docker rm brine-agent
```

## Stacks on a host you cannot reach

When a host is offline, refused or removed, a stack's page offers two ways out:

:::caution
**Forget this stack** deletes the stack's files and their history from Brine, so
download any that are not in Git first. Neither choice stops or removes anything
on the old host.
:::

- **Move to another host** keeps the stack's files, but not its volumes or data.
  It turns Git auto-deploy off. Save triggers and backups again.
- **Forget this stack** deletes Brine's record of the stack, files included.

The containers, volumes and data on the old host stay, and may still run. Ports or
names can then be in use twice.

While the host is still added, a request with no answer blocks both. If the host
is gone for good, remove it first.
