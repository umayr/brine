---
title: Move from Quadlet with Dill
description: Convert Podman Quadlet units to a recipe and switch a running app to dill.
---

Switch a running [Quadlet](https://docs.podman.io/en/latest/markdown/podman-systemd.unit.5.html) app to `dill` and keep its volumes.

The app is down while you switch. With Brine, use **New stack → Paste Compose**, which takes Quadlet files too. Here you need `dill-import`, which you build from the source with Go: `make dill`.

## Convert

1. Convert the folder of your units:

   ```sh
   dill-import quadlet --pin-volumes ~/.config/containers/systemd/notes > compose.pkl
   ```

2. Add `name = "notes"` if it is not there, and read every comment.

`--pin-volumes` is for units that run now. Volumes, networks and container names stay, and you get the command that stops the units.

## Switch

:::caution
Back up the volumes and folders first. Dill does not back up data.
:::

1. Stop the units and move their files away, or systemd starts them again. Use the command that `dill-import` printed, such as:

   ```sh
   systemctl --user stop web.service && mkdir -p ~/quadlet-old && mv ~/.config/containers/systemd/notes/web.container ~/quadlet-old/ && systemctl --user daemon-reload
   ```

2. Read the plan, then deploy:

   ```sh
   dill --env-file env -f compose.pkl plan
   dill --env-file env -f compose.pkl up
   ```

The file `env` holds your variables as `DILL_VAR_NAME=value`. Without variables, leave `--env-file` out.

## Go back

Run `dill down`, move the files back, run `systemctl --user daemon-reload` and start the units. Never run both on the same data.

<details>
<summary>What converts to what</summary>

| Quadlet | Recipe |
|---|---|
| `.container` | A service, named after the file |
| `.volume` | A volume; external when the unit runs |
| `Volume=data:/data` | An external volume, which must exist |
| `.network` | A network |
| `Network=vpn.container` | `network { service = "vpn" }` |
| `.pod` | One service holds the ports, the others share its network |
| `After=`, `Requires=` | `dependsOn` |
| `Environment=`, `EnvironmentFile=` | `environment`; env file values become variables |
| `[Service] Restart=` or `WantedBy=` | `restart`. With neither, `"no"` |
| `Secret=…,type=env` | A variable, which is not a secret |
| A mounted `Secret=` | A [secret file](/dill/commands/#secret-files): write its value before you deploy |

`%h` and `%t` can become the variables `HOME_FOLDER` and `RUNTIME_FOLDER`.

</details>

<details>
<summary>When something is left out or refused</summary>

`.kube` and `.build` units, timers, drop-in folders, templates and most `[Unit]` and `[Service]` keys are left out. The recipe's comments name them. A secret mounted outside `/run/secrets` is left out too.

The import fails on `PodmanArgs=`, `GlobalArgs=`, user namespaces, security labels and profiles, `Rootfs=`, images of a `.build` unit, unknown keys and units that wait in a circle. The limit is 100 files and 1 MiB together.

</details>

<details>
<summary>Root units, copied files, or a plan that fails</summary>

- For root units, use `sudo systemctl` and `/root/quadlet-old`.
- If you convert a copy of the files, add `--project-dir` with their folder on the host.
- The plan fails while a unit still runs one of the containers, and names it.

The files are read as text; nothing in them is run. Give folders or files.

</details>
