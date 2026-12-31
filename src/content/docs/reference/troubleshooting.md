---
title: Troubleshooting
description: Common problems with Brine, why they happen and what to do.
---

Find what you see, then what to do.

For a failed deploy, first open its line on the stack's **Overview**.

## Signing in and starting

| You see | Why | Do |
|---|---|---|
| You lost the password | Brine keeps only its hash | [Reset it](/access/sign-in/#lost-the-password). Change a password set by flag or variable there |
| Brine does not start and names a file | It is damaged, or a newer Brine wrote it | [Fix the damaged file](/reference/upgrade/#fix-a-damaged-file) |
| `the engine does not see Brine's data folder` | The folder's path differs inside Brine's container | Mount it at the same path inside and outside, and name it with `--data-dir` |

## Deploys

![A deploy that failed and went back to the old containers](shot:deploy-rolled-back)

:::danger
Where a recipe has a `remove` command, automatic deploys and scheduled backups delete expired saved data without asking, for good. Fix a wrong clock first.
:::

| You see | Why | Do |
|---|---|---|
| **Unknown**, the stack is blocked | Brine cannot tell what happened | Check what runs, then press **Unblock** |
| `request journal unavailable; inspection required` | The disk is full | Free space, check the host, then **Unblock** |
| `the request was already sent or no longer exists` | The clock was ahead when the stack was made | Plan again after the clock passes that time, or make the stack again |
| `secret files need a rootful engine without user namespace remapping` | Rootless engine, or user namespaces | Use a rootful engine, or a variable, which others on the host can read |
| `permission denied` on a folder | Perhaps the folder's SELinux label | Set [`relabel`](/recipes/fields/#mount); for system folders use a folder of the app |
| Saved data is listed as **expired** | The host's clock is far ahead | Fix the clock before the next deploy |
| **The stack's target changed**, and incoming webhooks stop | The engine socket path changed, or the stack moved | Use the old path, or save each update rule and trigger again |
| No saved data is listed after you reinstall the engine or restore Brine | Perhaps the engine has a new ID, which Brine files records under | Check the copies by hand before you deploy |

## Apps

| You see | Why | Do |
|---|---|---|
| Down after a reboot, though its storage is there | The engine does not try again | Get Brine or the agent running, or `docker start` it |
| Down after every reboot | An older Podman, such as 5.4, with `unless-stopped` | Set `restart = "always"` |
| The host cannot reach a `macvlan` app | Linux does not pass that traffic | Add a second, normal network |
| `cannot join network`, or **no network** | The service whose network it shares restarted | Brine restarts it. Else restart it after that service |
| Answers only sometimes | Another machine uses the fixed address | Keep it out of the router's pool |
| **Killed** though you stopped it | Docker does not record who; Podman 5 forgets at reboot | Nothing is wrong |
| **Stopped** though it crashed | You once sent it a signal with `docker kill`, which counts as a stop | Start it |
| A host shows **Engine unavailable** after a Docker restart | Perhaps live restore replaced the socket file | `docker restart brine-agent` |

## Images

:::caution
Never run `docker system prune -a`, `docker container prune` or `docker volume prune` on a Brine host. They remove images and containers that Brine needs to go back.
:::

| You see | Why | Do |
|---|---|---|
| `its image is no longer on the host`, or `cannot go back to this version` | A prune removed the image | Get the same image back onto the host, and do not prune again |
| An image you still need was removed as unused | Only another tool used it, and Brine could not know | Pull it again, and untick it next time |

## Bringing in a running app

Read the blockers and notes before **Create**.

Brine cannot take over more than one copy of a service, a GPU that is not NVIDIA's, or more than 100 containers.

`podman-compose` does not record `depends_on`, and Podman does not report GPUs: add them yourself.
