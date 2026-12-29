---
title: Set up a service
description: Set the image, ports, health check, start order, limits and GPU of one container.
---

Set what one container runs and what it may use.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "photos"
services {
  ["web"] {
    image = "ghcr.io/example/photos:2.4"
    ports { ["web"] { target = 3000; published = 8081 } }
    environment { ["TZ"] = "Europe/London" }
    healthcheck { test = "wget -q -O /dev/null http://127.0.0.1:3000/ || exit 1" }
  }
}
```

Only `image` is required. Use a version tag, not `latest`.

## Open ports

`target` is the port in the container, `published` the one on the host. Without `published`, nothing is opened.

Everyone who reaches the host reaches the port. Add `hostIp = "127.0.0.1"` to allow only the host.

## Check its health

Without a `healthcheck` in the recipe, a running container counts as working. Use a command that the image has: `wget` in most Alpine images, `curl` in many others.

A text in `test` runs in the container's shell. A list, such as `{ "pg_isready" }`, runs a program. The program must be in the image.

## Start after another service

```pkl
dependsOn {
  ["db"] { condition = "healthy" }
}
```

| `condition` | Waits until `db` |
|---|---|
| `ready` (default) | Is healthy if the recipe checks it, else running |
| `started` | Is running |
| `healthy` | Passes its check, or the image's check |
| `completed` | Has ended without error. `db` needs `restart = "no"` |

## Limit and harden it

:::danger
`privileged = true`, `pidMode = "host"` and some capabilities, such as `SYS_ADMIN`, give the container control of the host. Brine refuses to deploy them; only [`dill` on the host](/dill/commands/#privileged-services) can.
:::

```pkl
memLimit = 512.mib
cpus = 1.5
noNewPrivileges = true
capDrop { "ALL" }
```

Add one hardening setting at a time and check that the app still works.

<details>
<summary>Use a GPU</summary>

For NVIDIA, write `gpus = "all"`, `gpus = 1` or `gpus { "0" }`, as `nvidia-smi -L` names it. The host needs the driver and the NVIDIA Container Toolkit. On Docker, video encoding also needs the variable `NVIDIA_DRIVER_CAPABILITIES` set to `compute,video,utility`.

For AMD or Intel, pass the device and its group:

```pkl
devices { new { hostPath = "/dev/dri" } }
groupAdd { 992 }
```

Replace `992` with what `stat -c %g /dev/dri/renderD128` prints on the host. AMD compute also needs `/dev/kfd`. With rootless Podman, its user must be able to open the device.

</details>

<details>
<summary>Change the command, the user or the restart policy</summary>

```pkl
command { "serve"; "--port"; "3000" }
user = "1000:1000"
restart = "always"
```

`command` replaces the image's arguments, `entrypoint` its program. `restart` is `"unless-stopped"` unless you set `"always"`, `"on-failure"` or `"no"`.

</details>

<details>
<summary>Harden further, or cap logs and processes</summary>

```pkl
pidsLimit = 200
logging { driver = "json-file"; maxSize = 10.mib; maxFile = 3 }
readOnlyRootFilesystem = true
capAdd { "NET_BIND_SERVICE" }
mounts { ["/tmp"] { tmpfs = true; size = 64.mib } }
```

Podman takes no `maxFile`.

</details>

<details>
<summary>When a service stays down after a Podman reboot</summary>

An older Podman, such as 5.4, leaves `unless-stopped` services down. The plan warns you; set `restart = "always"`. Podman also needs [its restart service turned on](/hosts/podman/).

</details>
