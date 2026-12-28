---
title: Troubleshooting
description: Common problems with Brine, why they happen and what to do.
---

Find what you see, then why it happens and what to do. For a failed deploy, open the line
about it on the stack's **Overview** first.

## Signing in and starting

| You see | Why | Do |
|---|---|---|
| You lost the password | Brine keeps only its hash | Stop Brine and [reset it](#reset-the-password) |
| Brine does not start and names a file | It is damaged, or a newer Brine wrote it | [Go back](/reference/upgrade/#when-brine-names-a-damaged-file) or restore the file |
| A review of a stack with `./` folders fails | The data folder has another path inside the container | Mount it at the same path inside and outside, and name it with `--data-dir` |

## Deploys

The result of a deploy names each container and what happened to it.

![A deploy that failed and went back to the old containers](shot:deploy-rolled-back)

| You see | Why | Do |
|---|---|---|
| **Unknown**, the stack is blocked | Brine cannot tell what happened | Check what runs, then press **Unblock** |
| `request journal unavailable; inspection required` | The disk is full | Free space, check the host, then **Unblock** |
| Apply says the request was already sent or no longer exists | The clock was ahead when the stack was made | Wait until the clock passes that time and plan again, or make the stack again |
| Plan, Deploy, Start and Restart refused for a secret | Rootless engine, or user namespaces | Use a rootful engine, or a variable, which others on the host can read |
| `permission denied` on a folder | SELinux label (**may**) | Set [`relabel`](/recipes/fields/#mount); for system folders use a folder of the app |
| Snapshots are listed as expired | The host's clock is far ahead | Fix the clock before the next deploy |
| Backup schedule is for another target, triggers stop | The engine socket path changed | Use the old path, or save each schedule and trigger again |
| Empty snapshot list after a new engine or restore | Records belong to the engine's ID (**may**) | Keep the old state folder and check by hand before you deploy |

:::danger
Automatic deploys delete expired snapshots without review, at most ten each time, and that
cannot be undone. Fix a wrong clock first.
:::

## Apps

| You see | Why | Do |
|---|---|---|
| Down after a reboot, storage is there | The engine does not try again | Get Brine or the agent running, or run `dill start` |
| Down after every reboot | An older Podman, such as 5.4, with `unless-stopped` | Set `restart = "always"` |
| The host cannot reach a `macvlan` app | Linux does not pass that traffic | Add a second, normal network |
| `cannot join network`, or no network | The service whose network it shares restarted | Brine restarts it; otherwise restart it after its owner |
| Answers only sometimes | Another machine uses the fixed address | Keep it out of the router's pool |
| **Killed** though you stopped it | Docker does not record who; Podman 5 forgets at reboot | Nothing is wrong |
| **Stopped** though it crashed | A signal you sent through the engine counts as a stop | Start it |
| After a Docker restart, a host shows **Engine unavailable** | Live restore replaced the socket file (**may**) | `docker restart brine-agent` |

## Images

| You see | Why | Do |
|---|---|---|
| "the image of this data is no longer on the engine", or **Go back** refused | A prune removed it | Do not prune a host that Brine uses |
| A needed image was removed as unused | Another tool used it, unnoticed | Pull it again, and untick such images |
| A bare image ID after a build on Docker 29 | Building over a tag deletes the old image | Give each build its own tag |

:::caution
Never run `docker system prune -a`, `docker container prune` or `docker volume prune` on a
host that Brine uses. They remove images and containers that Brine needs to go back.
:::

## Bringing in a running app

Read the blockers and notes before **Create**. Brine cannot take over more than one copy of
a service, a GPU that is not NVIDIA's, or more than 100 containers. `podman-compose` does
not record `depends_on`, and Podman does not report GPUs: add them yourself.

## Reset the password

```sh
docker stop brine
docker run --rm --entrypoint brine -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v%VERSION% --reset-owner-password --data-dir /var/lib/brine
docker start brine
```

Without a container, stop the service and run `brine --reset-owner-password --data-dir
/var/lib/brine` as its user. It prints a new password once, keeps the user name and API
token, and revokes the metrics key. A second factor stays; `--reset-second-factor` removes
it. A password set by a flag or variable is changed there.
