---
title: Check containers and logs
description: See what runs on your hosts, read logs and open a shell in a container.
---

See what runs on every host, read logs and open a shell.

**Containers** lists them all, grouped by stack, job containers included. Containers from other tools are under **Other tools**.

![The Containers page](shot:containers)

Press a container to start, stop or restart it. **Emergency stop** stops it outside its stack, until the stack's next start or deploy.

| State | Means |
|---|---|
| **Stopped** | It ended cleanly, or someone stopped it |
| **Crashed** | It ended with an error, or ran out of memory |
| **Killed** | Exit code 137, and nobody is known to have stopped it |
| **Restarting** | The engine restarted it less than two minutes ago |
| **Unknown** | The engine did not say. Look again before you act |

## Read logs

1. Open a stack's **Logs** tab.
2. Press a service to hide it, or pick one container under **Show**.
3. Press **Save** to put the lines, or a time span, in a file.

A container's logs are gone when it is replaced or removed. **Settings → Logs** sets how logs open: together or one container, the lines, times and wrapping.

## Open a console

A console is a `bash` or `sh` shell in a running container. Only an owner in a browser can use it. Brine needs HTTPS and `--secure-cookies`, or a loopback address such as `http://127.0.0.1:8080`.

1. Turn it on. For Brine's host, use the **Console** switch on its page under **Hosts**. For another, [allow consoles](/hosts/settings/#change-access-or-engine).
2. Open a container and press **Console**, then **Start console**.

:::caution
Closing a console does not stop the commands that you started.
:::

## If a host does not answer

Its group says **Not connected**, **Refused**, **Engine unavailable** or **No answer**. When a later read fails, the last rows stay, dimmed, under **Not refreshed since …**. Press **Retry**. No count means unknown, not zero. After an **unknown** action, look again before you repeat it.

Free disk space on [Images, networks and volumes](/hosts/resources/).

<details>
<summary>A console is refused or closes</summary>

Brine refuses containers that are privileged, share a host namespace or mount the engine socket. Images need a shell. Only one console is open at a time in all of Brine. It closes after 30 idle minutes or 8 hours.

Behind a proxy, [set it up for WebSockets](/access/security/#open-brine-to-your-network).

</details>

<details>
<summary>You see Killed or cannot start a container</summary>

On Docker, a container that you stopped by hand can show **Killed**. It ignored the stop, and its restart policy is `no` or `on-failure`.

When Brine cannot confirm a container's stack, **Emergency stop** is the only action.

</details>

<details>
<summary>Log lines are missing</summary>

Under **Options**, choose 100, 500 or 1,000 lines. A page keeps 5,000. Brine follows at most 30 containers at once on a host, for all open pages together.

</details>
