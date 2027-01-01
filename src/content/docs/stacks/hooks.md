---
title: Ask an app before stopping it
description: Make an app say not now before Brine stops it, and run jobs before a stop and after a start.
---

Let an app say **not now** before Brine stops, restarts or updates it. For example, while somebody plays.

:::caution
One **not now** holds back the whole request for that stack, its other services included.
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

**Plan** names the app that asks first and its job; it runs nothing. Before a request stops, replaces, restarts or removes the container, Brine asks. If the job says no, nothing changes. A dialog shows the app's line. Press **Stop anyway** to go ahead, or **Deploy anyway** for a deploy.

![An app that says not now](shot:not-now)

## Updates by themselves

Work without a person, such as an update rule or a Git deploy, never goes ahead over a no. Brine asks again every 5 minutes. A webhook or schedule gives up after an hour. After a day of no, **Needs attention** says so, and an [alert](/automation/alerts/) can tell you.

## Before a stop, after a start

`beforeStop` jobs run once every `canStop` job said yes, before anything is stopped, saved or replaced. The first that fails ends the request with nothing stopped. `afterStart` jobs run after every start that Dill makes, once ready and after `afterUp`. A failure leaves the change applied.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "arcade"
jobs {
  ["save-world"] { runIn = "game"; command { "cp"; "-a"; "/data/world"; "/data/world.bak" } }
}
services {
  ["game"] {
    image = "ghcr.io/example/game:2.4.1"
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1:8080/ || exit 1" }
    mounts { ["/data"] { volume = "data" } }
    hooks { beforeStop { "save-world" } }
  }
}
volumes { ["data"] {} }
```

<details>
<summary>When Brine does not ask</summary>

- The service is stopped or already restarting.
- The recipe no longer has the service.
- An update failed and Dill goes back, or you recover or take over a stack.
- **Restart unhealthy apps** restarts it.

A check in a paused container fails. A job that several services name runs once.

</details>
