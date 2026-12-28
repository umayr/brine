---
title: Troubleshooting
description: Common problems with Brine, why they happen and what to do.
---

Find what you see, then why it happens and what to do. For a failed deploy, open the line
about it on the stack's **Overview** first.

## Signing in and starting

| You see | Why | Do |
|---|---|---|
| You lost the password | Brine keeps only its hash | [Reset it](/access/sign-in/#lost-the-password). A password set by a flag or variable is changed there instead |
| Brine does not start and names a file | It is damaged, or a newer Brine wrote it | [Go back](/reference/upgrade/#when-brine-names-a-damaged-file) or restore the file |
| `the engine does not see Brine's data folder` | The folder has another path inside Brine's container than on the host | Mount it at the same path inside and outside, and name it with `--data-dir` |

## Deploys

The result of a deploy names each container and what happened to it.

![A deploy that failed and went back to the old containers](shot:deploy-rolled-back)

| You see | Why | Do |
|---|---|---|
| **Unknown**, the stack is blocked | Brine cannot tell what happened | Check what runs, then press **Unblock** |
| `request journal unavailable; inspection required` | The disk is full | Free space, check the host, then **Unblock** |
| `the request was already sent or no longer exists` | The clock was ahead when the stack was made | Wait until the clock passes that time and plan again, or make the stack again |
| `secret files need a rootful engine without user namespace remapping` | Rootless engine, or user namespaces | Use a rootful engine, or a variable, which others on the host can read |
| `permission denied` on a folder | The folder's SELinux label (**may**) | Set [`relabel`](/recipes/fields/#mount); for system folders use a folder of the app |
| Saved data is listed as **expired** | The host's clock is far ahead | Fix the clock before the next deploy |
| **Backup schedule is for another target**, and incoming webhooks stop working | The engine socket path changed | Use the old path, or save each schedule and trigger again |
| No saved data is listed after you reinstall the engine or restore Brine | Brine files the records under the engine's ID (**may**) | Check the copies by hand before you deploy |

:::danger
Where a recipe has a `remove` command, automatic deploys delete expired saved data without
asking, and that cannot be undone. Fix a wrong clock first.
:::

## Apps

| You see | Why | Do |
|---|---|---|
| Down after a reboot, though its storage is there | The engine does not try again | Get Brine or the agent running, or start it with `docker start` |
| Down after every reboot | An older Podman, such as 5.4, with `unless-stopped` | Set `restart = "always"` |
| The host cannot reach a `macvlan` app | Linux does not pass that traffic | Add a second, normal network |
| `cannot join network`, or **no network** | The service whose network it shares restarted | Brine restarts it. Otherwise restart it after that service |
| Answers only sometimes | Another machine uses the fixed address | Keep it out of the router's pool |
| **Killed** though you stopped it | Docker does not record who; Podman 5 forgets at reboot | Nothing is wrong |
| **Stopped** though it crashed | You once sent it a signal with `docker kill`, and the engine counts that as a stop | Start it |
| After a Docker restart, a host shows **Engine unavailable** | Live restore replaced the socket file (**may**) | `docker restart brine-agent` |

## Images

| You see | Why | Do |
|---|---|---|
| `its image is no longer on the host`, or `cannot go back to this version` | A prune removed the image | Get the same image back onto the host, and do not prune again |
| An image you still need was removed as unused | Only another tool used it, and Brine could not know | Pull it again, and untick it next time |

:::caution
Never run `docker system prune -a`, `docker container prune` or `docker volume prune` on a
host that Brine uses. They remove images and containers that Brine needs to go back.
:::

## Bringing in a running app

Read the blockers and notes before **Create**. Brine cannot take over more than one copy of
a service, a GPU that is not NVIDIA's, or more than 100 containers. `podman-compose` does
not record `depends_on`, and Podman does not report GPUs: add them yourself.
