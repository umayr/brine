---
title: Containers, logs and console
description: See what runs on your hosts, read logs and open a shell in a container.
---

**Containers** lists what runs on every host, grouped by stack. Containers from
other tools are under **Other tools**.

![The Containers page](shot:containers)

Press a container to start, stop or restart it and to see its usage, mounts,
networks and labels. For a stack's container, Brine does this through the stack.
**Emergency stop** stops it directly; the stack's next start or deploy brings it
back. It is the only action when Brine cannot confirm which stack it belongs to.

| State | Means |
|---|---|
| **Stopped** | It ended cleanly, or someone stopped it |
| **Crashed** | It ended with an error, or ran out of memory |
| **Killed** | Exit code 137, and nobody is known to have stopped it |
| **Restarting** | The engine restarted it less than two minutes ago |
| **Unknown** | The engine did not say. Look again before you act |

On Docker, a container that you stopped by hand can show **Killed** if it ignored
the stop and its restart policy is `no` or `on-failure`.

## Logs

A stack's **Logs** tab shows its containers together, each line with its service.
Press a service to hide it, or pick one container under **Show**. Under
**Options** choose how many lines (100, 500 or 1,000), times and wrapping.
**Save** puts the shown lines, or a time span, in a file.

![Logs of a stack with several services](shot:logs)

Brine follows at most 30 containers at once on a host, for all open pages
together. A page keeps 5,000 lines. When a container is replaced or removed, its
logs are gone.

## Console

A console is a `bash` or `sh` shell in a running container. Turn it on first; it
is off at first:

- Brine's own host: the **Console** switch on its page under **Hosts**.
- Another host: **Allow consoles**, when you add it or
  [change its access](/hosts/settings/#access-console-and-engine).

Only an owner signed in with a browser can use it. Brine must be on HTTPS and
started with `--secure-cookies`, or opened at a loopback IP address such as
`http://127.0.0.1:8080`. A proxy must keep `Host` and `Origin`, allow WebSockets
and not log `Sec-WebSocket-Protocol`.

Open a container, press **Console**, then **Start console**. Only one console is
open at a time in all of Brine. It closes after 30 idle minutes or 8 hours.

**Closing a console does not stop the commands you started.**

Brine refuses a console for containers that are privileged, share a host
namespace or mount the engine socket, and for images without a shell.

## If a host does not answer

Its group says **Not connected**, **Refused**, **Engine unavailable** or **No
answer**. No count means unknown, not zero. An action that times out is
**unknown**: look again before you repeat it.

Images and their disk use are on [Images, networks and volumes](/hosts/resources/).
