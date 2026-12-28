---
title: Known limits
description: What Brine and Dill do not do, and where Docker and Podman differ.
---

Here is what Brine does not do, so that you know before you rely on it. **May** marks what
has not been confirmed on a real system.

## Stacks, groups and runs

- A stack has one host. Changing it moves no data; [move the stack](/stacks/move/).
- A run does its stacks one at a time, and a restart of Brine ends it.
- [Groups](/stacks/groups/) order only the apps that Brine starts, not those the engine
  starts.
- Brine does not build images, and does not run Swarm or Kubernetes.

## Updates

- A version is judged by its number, not its date. An old tag with a higher number is
  offered as newer, and an update rule would take it.
- A waiting time counts from when Brine first saw a version.
- A rule knows an update is bad only when the deploy fails, so add health checks. A
  rollback does not undo changes to data.
- Saved registry logins serve deploys, updates and update checks, not pulls from the
  images page or `dill`. A Docker Hub login is not used with registry mirrors, and on
  Podman only for images that start with `docker.io/`.

## Git

- Changes from Brine reach only Pkl files directly in a stack's folder.
- Git LFS files are not fetched, and a stack's folder cannot be inside a submodule.

## Containers and networks

- Unused images are removed only after you review them. Volumes, containers and build
  cache are not pruned.
- Logs are read only from containers that exist.
- The last container of each job stays until the job runs again or its stack goes.
- Shared networks are bridge networks with IPv4 that you choose. Routes of a VPN such as
  Tailscale, in their own table, are not checked.
- Brine does not know that a stack uses an external network until it has planned it.
- Live figures work for up to 128 hosts. Some engines report no container stats.

## Moving a stack with data

- Both hosts need the same engine kind and CPU architecture.
- Sockets are not copied. Device files stop the move, and so does a file with about 50,000
  holes.
- Volumes used only by snapshots, and saved snapshots, stay on the old host.
- The app is down for the whole copy, and the data goes through Brine.
- After **Unlock the new host**, the move cannot be cancelled until that host answers.
- SELinux, and Docker with user namespaces, are untested (**may**).

## The files of a stack's data

A stack without containers shows none. Other volume drivers and single mounted files
cannot be opened. A file that is being written can arrive half old, half new. Holes and
hard links can make a folder larger than on disk.

## Docker and Podman

| Refused | On |
|---|---|
| Ports not opened on the host, `network = "bridge"`, `local` logs, `maxFile`, `compress`, a colon in a device path | Podman |
| Device permissions without both `r` and `w` | rootless Podman |
| More than one network for a service | Podman before 5 |
| `macvlan`, `ipvlan` | rootless engines, Podman before 5 |
| Privileged settings and secret files | rootless engines; secret files also with user namespaces |

A change made outside Brine to some settings does not show in a Podman plan: the platform
variant, `capDrop`, `sysctls`, `relabel` and, when rootless, devices. On Podman,
`host-gateway` means `host.containers.internal`, and your own `dns` can break name lookup
between services. Shared and slave bind mounts may be refused without root.

`dill caps --engine podman` lists the engine's limits.
