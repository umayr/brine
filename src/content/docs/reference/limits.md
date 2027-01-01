---
title: Known limits
description: What Brine and Dill do not do, and where Docker and Podman differ.
---

Check what Brine does not do before you rely on it.

**May** marks what has not been confirmed on a real system.

## Stacks, groups and routines

- A stack has one host. Changing it moves no data; [move the stack](/stacks/move/).
- A routine does its stacks one at a time. After a restart, a run that was planning ends **interrupted**. One that was running goes on if a schedule or webhook started it, or if whoever started it may still deploy every stack.
- Brine keeps at most 50 routines, 20 steps in each and 100 stacks over its steps. It keeps the last 10 runs of each.
- A foundation list holds at most 20 stacks. [Groups](/stacks/groups/) and [foundations](/stacks/keep-running/#start-first-update-last) order only apps that Brine starts, not those the engine starts.
- Brine does not build images, and does not run Swarm or Kubernetes.

## Updates

- A version is judged by its number, not its date. An old tag with a higher number counts as newer, and an update rule takes it.
- A waiting time counts from when Brine first saw a version.
- A rule knows an update is bad only when the deploy fails, so add health checks. A rollback does not undo changes to data.
- Saved registry logins serve deploys, updates and update checks. They do not serve **Resources → Images** or `dill`.
- A Docker Hub login is not used with registry mirrors. On Podman it works only for images that start with `docker.io/`.

## Git

- Changes from Brine reach only text files in a stack's own folder, not files shared from elsewhere.
- Git LFS files are not fetched. A stack's folder cannot be inside a submodule.

## Containers and networks

- Unused images are removed only after you review them. Volumes, containers and build cache are not pruned.
- Logs are read only from containers that exist.
- Shared networks are bridge networks with IPv4 that you choose. Routes of a VPN such as Tailscale, in their own table, are not checked.
- Brine knows that a stack uses an external network only once it has planned it.
- [Git access](/stacks/git-access/) is only for stacks without a repository of their own.
- Some engines report no container stats.

## Moving a stack with data

- Both hosts need the same engine kind and CPU architecture.
- Sockets are not copied. Device files stop the move.
- Volumes used only by snapshots, and saved snapshots, stay on the old host.
- The app is down for the whole copy, and the data goes through Brine.
- After **Unlock the new host**, the move cannot be cancelled until that host answers.
- SELinux, and Docker with user namespaces, are untested (**may**).

## Files of a stack's data

- A stack without containers shows none.
- Other volume drivers and single mounted files cannot be opened.
- A file that is being written can arrive half old, half new.

## Docker and Podman

| Refused | On |
|---|---|
| Ports not opened on the host, `network = "bridge"`, `local` logs, `maxFile`, `compress`, a colon in a device path | Podman |
| Device permissions without both `r` and `w` | rootless Podman |
| More than one network for a service or job | Podman before 5 |
| `macvlan`, `ipvlan` | rootless engines, Podman before 5 |
| Privileged settings and secret files | rootless engines; secret files also with user namespaces |

On Podman:

- A plan does not show some changes made outside Brine: platform variant, `capDrop`, `sysctls`, `relabel` and, when rootless, devices.
- `host-gateway` means `host.containers.internal`.
- Your own `dns` can break name lookup between services.
- Shared and slave bind mounts may be refused without root.

`dill caps --engine podman` lists the engine's limits.
