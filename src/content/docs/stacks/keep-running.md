---
title: Keep apps running
description: Let Brine start apps when late storage arrives, restart unhealthy ones and fix shared networks.
---

Let Brine bring an app back when it did not start or stopped working.

## Choose what Brine does

Open **Settings → Reliability**:

| Setting | Default |
|---|---|
| **Start apps when storage is back** | On. **Alert when still waiting after** 10 minutes |
| **Restart unhealthy apps** | Off. After 5 minutes, at most 3 **Tries** |

A stack can differ: press its name, then **Change** beside **Reliability**. Only an owner signed in with a browser can change these. Webhooks must be on, which they are by default.

## Storage that is late after a reboot

A NAS can be mounted later than Docker or Podman starts, and an app would then run on an empty folder. Put a marker file on the storage once, readable by all:

```sh
printf nas-photos > /mnt/nas/photos/.dill-storage
```

Then tell the recipe to expect it:

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
services {
  ["web"] {
    image = "nginx:1.29"
    mounts { ["/data"] { bind = "/mnt/nas/photos"; expect { id = "nas-photos" } } }
  }
}
```

A deploy, start or restart is refused if the marker is missing or wrong. After a reboot, the app shows **waiting for storage**, and Brine starts it once the right marker is there.

- A stack deployed without this protection is not held back until you recreate its containers. **Change** beside **Reliability** then offers **Hold until storage is there**.
- Brine (and the agent on a paired host) must run when the storage comes back.
- Storage that vanishes while an app runs gives an alert within about 15 minutes. Nothing is stopped.
- It does not work for stacks with a `privileged` service or a shared network, or for volumes on Podman before 5.4.
- A restore that empties the folder must not delete the marker.
- On Podman, mount an NFS export on the host and use a folder on it.

## Apps that share a network

A service with `network { service = "vpn" }` uses the network of `vpn`. If `vpn` restarts alone, the others run without a network and show **no network**. With **Start apps when storage is back** on, Brine restarts them once `vpn` runs. Restarting or updating `vpn` through Brine restarts them too.

## Restart unhealthy apps

A service with a health check that keeps failing for the time you set is restarted. The second try comes at least 15 minutes later, further ones an hour apart. After the last, you get an [alert](/automation/alerts/). An hour of health or a deploy starts the count again.

A service without a health check is never restarted.

## When Brine does nothing

- You stopped the stack, or it is being moved.
- A request on it is open or its outcome is unknown.
- Brine never deployed it, or an agent changed its files and nobody has planned them.
- The agent on the host is too old: the page says **not supported**.

Each start and restart shows in **History** as **Brine (reliability)**.

## Limits and free disk

**Settings → Reliability** also has **Limits for apps without their own**: a memory limit, a process limit and the size and number of log files, for containers whose recipe sets none. They are off until you set them, because an app gets them by being recreated at its next deploy. **Plan** shows each change.

A deploy that creates a container, or an image pull, is refused when the engine's disk has less than 2 GiB free. Change the amount there, or set 0 to check nothing.
