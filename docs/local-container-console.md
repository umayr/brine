# Container console

A console is a shell inside a running container: `/bin/bash`, or `/bin/sh` if the
image has no bash. It runs as the container's user. It is **off by default**, and
each machine has one switch:

- **Brine's own machine:** start Brine with `--console`.
- **A paired host:** tick **Allow consoles** in Add host or Edit host and run the
  new command there (it adds `--allow-console` to the agent). The host also needs
  deploy access.

Docker and Podman work the same. **Console** is on the container page and in a
stack's Containers list.

## What you need

Sign-in in a browser (API tokens are refused), and Brine opened over HTTPS with
`--secure-cookies`, or over plain HTTP on a loopback address such as
`http://127.0.0.1:8080`. A reverse proxy must keep `Host` and `Origin`, allow
WebSocket upgrades and not log the `Sec-WebSocket-Protocol` header.

## Refused containers

The console says why it refuses a container that is:

- not running,
- privileged,
- sharing a host namespace (network, PID, IPC, UTS or user),
- mounting the engine socket, or a folder that holds it,

or whose image has neither `/bin/bash` nor `/bin/sh`. These checks limit
mistakes; they don't make a console harmless. Commands can change the container,
read its secrets and reach what it can reach.

## Limits

One console at a time on Brine, and one on each host. It closes after 30 minutes
with nothing typed or printed, after 8 hours, after 16 MiB of input or 512 MiB
of output, when you sign out, and when Brine or the agent stops or the host is
removed.

**Closing a console does not stop what you started in it.** Check the container
if that matters. Brine records who opened a console, on which container and
host. It keeps nothing you type or see.
