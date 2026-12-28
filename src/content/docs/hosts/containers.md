---
title: Containers, logs and console
description: See what runs on your hosts, read logs, open a shell and free disk space.
---

**Containers** lists what runs on every host, grouped by stack. Containers from
other tools are under **Other tools**.

![The Containers page](shot:containers)

Press a container to start, stop or restart it and to see usage, mounts, networks
and labels. For a stack's container, Brine does this through the stack.
**Emergency stop** stops it directly; the stack's next start or deploy brings it
back. It is the only action when Brine cannot confirm the stack.

| State | Means |
|---|---|
| **Stopped** | It ended cleanly, or someone stopped it |
| **Crashed** | It ended with an error, or ran out of memory |
| **Killed** | Exit code 137 and nobody is known to have stopped it |
| **Restarting** | The engine restarted it less than two minutes ago |
| **Unknown** | The engine did not say. Read again before you act |

On Docker, a container you stopped by hand can show **Killed** if it ignored the
stop and its restart policy is `no` or `on-failure`.

## Logs

A stack's **Logs** tab shows its containers together, each line with its service.
Press a service to hide it, or pick one container under **Show**. Under
**Options** choose lines (100, 500 or 1,000), times and wrapping, or **Save** the
shown lines or a time span to a file.

![Logs of a stack with several services](shot:logs)

A page follows at most 30 containers and keeps 5,000 lines. A replaced or removed
container takes its logs with it.

## Console

A console is a `bash` or `sh` shell in a running container. It is off at first.
Turn on **Console** on the page of Brine's own host, or tick **Allow consoles**
for [another host](/hosts/settings/#access-console-and-engine).

It needs an owner signed in over HTTPS with `--secure-cookies`, or at a loopback
address. A proxy must keep `Host` and `Origin`, allow WebSockets and not log
`Sec-WebSocket-Protocol`.

Open a container, press **Console**, then **Start console**. One console per host
runs at a time. It closes after 30 idle minutes or 8 hours. **Closing does not
stop commands you started.**

Privileged containers, containers that share a host namespace or mount the engine
socket, and images without a shell are refused.

## Images and disk

**Resources → Images** lists images. **Pull** fetches one; for a private registry,
open **Private registry**. That login is not saved.

**Remove** on a line deletes an image that no container uses. **Disk usage** shows
what fills a host's disk, and an owner can **Remove** several unused images there.

Images that no stack here ran are unticked. Brine keeps images that a stack, a way
back or saved data still needs, and says why.

:::danger
Do not run `docker system prune -a`, `container prune` or `volume prune` (or the
Podman forms) on a host Brine deploys to. They delete images and volumes that
rollback and restore need.
:::

If nothing can be removed, the page says why. Often a stack needs one **Plan**
first.

## If a host does not answer

Its group says **Not connected**, **Refused**, **Engine unavailable** or **No
answer**. No count means unknown, not zero. An action that times out is
**unknown**: look again before you repeat it.
