---
title: Keep apps running
description: Let Brine start apps when late storage arrives, restart unhealthy ones and fix shared networks.
---

Have Brine bring back an app that did not start or stopped working.

Open **Settings → Reliability** and choose:

| Setting | Default |
|---|---|
| **Start apps when storage is back** | On. **Alert when still waiting after** 10 minutes |
| **Restart unhealthy apps** | Off. After 5 minutes, at most 3 **Tries** |

For one stack, press its name, then **Change** beside **Reliability**. Only an owner signed in with a browser can change these.

## Wait for late storage

A NAS can be mounted after Docker or Podman starts. The app then runs on an empty folder.

1. Put a marker file on the storage, readable by all:

   ```sh
   printf nas-photos > /mnt/nas/photos/.dill-storage
   ```

2. Add `expect` to the mount:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   name = "photos"
   services {
     ["web"] {
       image = "nginx:1.29"
       healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
       mounts { ["/data"] { bind = "/mnt/nas/photos"; expect { id = "nas-photos" } } }
     }
   }
   ```

3. **Plan** and apply.
4. If **Change** beside **Reliability** offers **Hold until storage is there**, press it. Until then, a reboot does not wait for the storage.

If the marker is missing or wrong, a deploy, start or restart is refused. After a reboot, the app shows **waiting for storage**. Brine starts it once the right marker is there.

## Restart unhealthy apps

Turn on **Restart unhealthy apps**. Brine then restarts a service whose health check keeps failing. After the last try, you get an [alert](/automation/alerts/). A service without a health check is never restarted.

## Start first, update last

Open **Settings → Reliability**. Beside **Foundations**, press **Choose stacks**, tick the stacks, then press **Save stacks**. Move them up or down with the arrows.

Where Brine starts apps itself, a foundation starts before every other stack, in its order. Update rules update foundations last, the last in the list first. Only an owner signed in with a browser can change them.

## Fix "no network"

A service with `network { service = "vpn" }` uses the network of `vpn`. If `vpn` restarts alone, that service shows **no network**.

Keep **Start apps when storage is back** on, and Brine restarts it once `vpn` runs.

<details>
<summary>If waiting for storage does not work</summary>

- It does not work for stacks with a `privileged` service or a shared network.
- It does not work for volumes on Podman before 5.4.
- On Podman, mount an NFS export on the host and use a folder on it.
- Brine must run when the storage comes back, and on a paired host the agent too.
- A restore that empties the folder must not delete the marker.
- Storage that vanishes while an app runs gives an alert within about 15 minutes. Nothing is stopped.

</details>

<details>
<summary>If Brine does not start or restart an app</summary>

Brine does nothing in these cases:

- You stopped the stack or that service, or the stack is being moved.
- A request on it is open or its outcome is unknown.
- Brine never deployed it.
- An agent changed its files, and nobody has planned them.
- The agent on the host is too old. The page says **not supported**.

A stopped service also holds those that share its network. Brine looks after the others, but may start them before what they depend on.

The second restart comes at least 15 minutes after the first, later ones an hour apart. An hour of health or a deploy starts the count again. **History** shows each start and restart as **Brine (reliability)**.

</details>

<details>
<summary>Limit apps, or if a deploy says the disk is full</summary>

Change the [limits for apps and the free disk a deploy needs](/hosts/settings/#set-limits-for-apps) on the same page.

</details>
