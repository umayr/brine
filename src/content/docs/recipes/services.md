---
title: Set up a service
description: Image, ports, environment, health check, limits, start order, restart and hardening of one container.
---

A service is one container that keeps running. This page shows the settings you change
most; [all recipe fields](/recipes/fields/) lists the rest.

## Image and command

```pkl
image = "ghcr.io/example/photos:2.4"
command { "serve"; "--port"; "3000" }
user = "1000:1000"
```

Only `image` is required. `command` replaces the image's arguments, and `entrypoint`
replaces its program. Use a version tag, not `latest`, so an update is your choice.

## Ports and environment

```pkl
ports {
  ["web"] { target = 3000; published = 8081 }
  ["admin"] { target = 9000; published = 9000; hostIp = "127.0.0.1" }
}
environment { ["TZ"] = "Europe/London" }
```

`target` is the port in the container, `published` the one on the host. Without
`published` nothing is opened. Without `hostIp`, everyone who reaches the host reaches
the port. The word, such as `web`, is only a name you use to change the port later.

## Health check

```pkl
healthcheck {
  test = "wget -q -O /dev/null http://127.0.0.1:3000/ || exit 1"
  interval = 30.s
}
```

A string runs in the container's shell. A list, such as `{ "pg_isready" }`, runs a
program. The program must be in the image. `healthcheck = false` turns off the image's
own check.

Add one where you can. Without it, a deploy counts a running container as working.

## Start order

```pkl
dependsOn {
  ["db"] { condition = "healthy" }
}
```

| `condition` | Waits until the other service |
|---|---|
| `ready` (default) | is healthy if the recipe gives it a check, else running |
| `started` | is running |
| `healthy` | passes its check, or the image's check |
| `completed` | has ended without error. It needs `restart = "no"` |

## Restart

`restart` is `"unless-stopped"` unless you set `"always"`, `"on-failure"` or `"no"`.

On an older Podman, such as 5.4, `unless-stopped` leaves a service down after a reboot.
The plan warns you; use `"always"`. Podman also needs its `podman-restart` service, and
rootless Podman needs `loginctl enable-linger`.

## Limits

```pkl
memLimit = 512.mib
cpus = 1.5
pidsLimit = 200
logging { driver = "json-file"; maxSize = 10.mib; maxFile = 3 }
```

A container over `memLimit` is killed by the engine. Podman takes no `maxFile`.

## Hardening

```pkl
noNewPrivileges = true
readOnlyRootFilesystem = true
capDrop { "ALL" }
capAdd { "NET_BIND_SERVICE" }
mounts { ["/tmp"] { tmpfs = true; size = 64.mib } }
```

Add one setting at a time and check that the app still works. Many images need to write
to their own file system or need a capability.

:::danger
`privileged = true`, `pidMode = "host"` and some capabilities, such as `SYS_ADMIN`, give
the container control of the host. Brine refuses to deploy them.
:::

Only [`dill` on the host](/dill/commands/#privileged-services) can deploy such a service.

## Give a service a GPU

For NVIDIA, write `gpus = "all"`, a number such as `gpus = 1`, or names as
`nvidia-smi -L` lists them: `gpus { "0" }`. The host needs the driver and the NVIDIA
Container Toolkit. On Docker, video encoding also needs the variable
`NVIDIA_DRIVER_CAPABILITIES` set to `compute,video,utility`.

For AMD and Intel, pass the device:

```pkl
devices { new { hostPath = "/dev/dri" } }
groupAdd { 992 }
```

`992` stands for the group of the device: run `stat -c %g /dev/dri/renderD128` on the
host. AMD compute also needs `/dev/kfd`. With rootless Podman, the user that runs Podman
must be able to open the device.
