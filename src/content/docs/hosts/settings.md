---
title: Manage a host
description: Change what a host allows, set limits for apps, upgrade its agent or remove it.
---

Change what a host allows, upgrade its agent or remove it.

As an owner, open **Hosts**, the host, then **Settings**.

![One host's page with its settings](shot:host-page)

## Change access or engine

:::caution
Changing the engine moves no containers or data: the new engine starts empty. Brine stops listing the old one's snapshots, so move your data first.
:::

1. Press **Change** beside **Access** and choose.
2. For a new engine, run the removal command that the dialog shows.
3. Run the new command on the host.

Less access applies at once, more when Brine accepts the command. For Brine's own host, **Console** is a switch.

| Engine change | How to move your stacks |
|---|---|
| Docker and Podman | [Move by hand](/stacks/move-by-hand/); Brine cannot move data |
| Rootful and rootless Podman | Add a second host with another name, [move each stack](/stacks/move/), remove the old one |

## Set limits for apps

One app without a memory limit can take down a host. Set defaults for all hosts under **Settings → Reliability**.

## Upgrade agents

Brine and its agents must run the same version. After you [upgrade Brine](/reference/upgrade/), it upgrades the agents that it may. Until then a host shows **refused**: its apps run, but Brine reads and deploys nothing there.

After an upgrade, the agent removes its earlier Brine images, except the previous one and any that a container uses.

## Remove a host

Press **Remove host** and type its name. Its containers and agent keep running. To remove the agent, run this there:

```sh
docker stop -t 200 brine-agent && docker rm brine-agent
```

On Podman, use `podman`.

## Free a stack from a dead host

If a host is offline, refused or removed, open the stack's page.

:::caution
**Forget this stack** deletes the stack's files and their history from Brine. Download any that are not in Git first.
:::

| Press | It |
|---|---|
| **Move to another host** | Keeps the files, not volumes or data. Turns Git auto-deploy off. Save triggers and backups again |
| **Forget this stack** | Deletes Brine's record of the stack, files included |

Neither stops anything there, so ports or names can clash.

<details>
<summary>Which limits you can set</summary>

| Setting | Meaning |
|---|---|
| **Memory limit** | 5 to 95 percent of the host's memory, per container. Off at first |
| **Process limit** | Processes per container. Off at first |
| **Log file size**, **Log files kept** | Rotate logs at a size in MiB. Off at first. Podman keeps one file. Does nothing for `journald`, and the plan says so |
| **Free disk before a deploy** | GiB. 2 at first, 0 checks nothing. With less free, updates and deploys that create a container are refused. Pulls by hand still work |

A recipe's own value wins. Running containers change only at their next deploy. **Plan** marks each change *host default*.

</details>

<details>
<summary>An agent does not upgrade</summary>

Brine upgrades an agent by itself when **Settings → Updates → Upgrade agents by themselves** is on, as at first. The host also needs deploy access, or **Upgrade by itself** ticked. Otherwise press **Upgrade** under **Agent**.

After a failure Brine tries again after 1, 5 and 15 minutes. Then press **Retry** under **Agent**, or run the command shown there.

Brine does not replace an agent that runs without a container, under Compose, systemd or Quadlet, with `--rm`, or without mounted folders. Put the new version there yourself. Keep the agent's folder, which holds its key: `/var/lib/brine-agent`, or `~/brine-agent` for rootless Podman.

</details>

<details>
<summary>Rename a host</summary>

Type a new **Name** and press **Rename**. Nothing is redeployed. Addresses of stacks use the name, as in `/stacks/nas/photos`, so old links and scripts stop working.

</details>

<details>
<summary>A stack cannot be moved or forgotten</summary>

While the host is still added, a request with no answer blocks both. If the host is gone for good, remove it first.

</details>
