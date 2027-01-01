---
title: Ask an app before stopping it
description: Make an app say not now before Brine stops it, and run jobs before a stop and after a start.
---

Ask an app before stopping it.

:::caution
A check that says not now stops the whole request, for every stack. **Stop anyway** stops the app all the same, while somebody plays.
:::

## Add the check

`canStop` names jobs that may say not now. A job with `runIn` runs its `command` in the running service. It sets only `command`, `user` and `timeout`, and only `canStop`, `beforeStop` and `afterStart` may name it.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "arcade"
jobs {
  ["nobody-playing"] {
    runIn = "game"
    command { "sh"; "-c"; "if [ -e /data/players ]; then echo 'playing ranked on a-server'; exit 1; fi" }
    timeout = 10.s
  }
}
services {
  ["game"] {
    image = "ghcr.io/example/game:2.4.1"
    restart = "unless-stopped"
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1:8080/ || exit 1" }
    mounts { ["/data"] { volume = "data" } }
    hooks { canStop { "nobody-playing" } }
  }
}
volumes { ["data"] {} }
```

Exit 0 is yes. Any other code says not now; its last line says why. A job that cannot run or is over its `timeout` (30 s without one) says not now too, showing **check failed**. An update runs the check in the old container.

## What you see

**Plan** names the app that asks first and its job; it runs nothing. Before a request stops, replaces, restarts or removes the container, Brine asks. If the job says no, nothing changes. A dialog shows the app's line and **Stop anyway** (or the action's word, such as **Deploy anyway**). Press **Stop anyway** to go ahead.

## Updates by themselves

Brine's own work, such as an update rule or schedule, never goes ahead over a no. It asks again later. After a day, **Needs attention** says so, and one [alert](/automation/alerts/) can tell you.

## Before a stop, after a start

`beforeStop` jobs run once every `canStop` job said yes, before anything is stopped, saved or replaced. The first that fails ends the request with nothing stopped. `afterStart` jobs run after every start that Dill makes, once ready and after `afterUp`. A failure leaves the change applied.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "arcade"
jobs {
  ["save-world"] {
    runIn = "game"
    command { "sh"; "-c"; "cp -a /data/world /data/world.bak" }
  }
  ["open-doors"] {
    runIn = "game"
    command { "sh"; "-c"; "date > /data/doors-open" }
  }
}
services {
  ["game"] {
    image = "ghcr.io/example/game:2.4.1"
    restart = "unless-stopped"
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1:8080/ || exit 1" }
    mounts { ["/data"] { volume = "data" } }
    hooks {
      beforeStop { "save-world" }
      afterStart { "open-doors" }
    }
  }
}
volumes { ["data"] {} }
```

<details>
<summary>When Brine does not ask</summary>

Brine does not ask a service that is stopped or restarting, nor when going back after a failed update, on a recovery or a take-over, nor a service the recipe no longer has. Paused checks fail. A job named by several services runs once.

</details>
