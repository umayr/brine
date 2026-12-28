---
title: Move from Quadlet with Dill
description: Convert Podman Quadlet units to a recipe and switch a running app to dill.
---

Here you turn [Quadlet](https://docs.podman.io/en/latest/markdown/podman-systemd.unit.5.html)
files into a recipe and switch to it. Your volumes are reused. The app is down while you
switch.

In Brine, use **New stack → Paste Compose**, which takes Quadlet files too. For the
command line you need `dill-import`, which you build from the source with `make dill`.

## Convert

```sh
dill-import quadlet --pin-volumes ~/.config/containers/systemd/notes > compose.pkl
```

Give folders or files. Use `--pin-volumes` when the units run now: volumes, networks and
container names stay as they are, and you get the command that stops the units. If you
read a copy of the files, add `--project-dir` with their folder on the host.

Add `name = "notes"` if the file has none, and read every comment. The files are read as
text; nothing in them is run.

## What converts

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

`%h` and `%t` can become the variables `HOME_FOLDER` and `RUNTIME_FOLDER`. Put variables
in a file `env` as `DILL_VAR_NAME=value`.

## Left out or refused

`.kube` and `.build` units, timers, drop-in folders, templates and most `[Unit]` and
`[Service]` keys are left out and named in the recipe's comments. A secret mounted outside
`/run/secrets` is left out too.

The import fails on `PodmanArgs=`, `GlobalArgs=`, user namespaces, security labels and
profiles, `Rootfs=`, images built by a `.build` unit, unknown keys and units that wait
for each other in a circle. The limit is 100 files and 1 MiB together.

## Switch

1. **Back up** the volumes and folders. Dill does not back up data.
2. Stop the units and move their files away, or systemd starts them again. Use the
   command that `dill-import` printed, which looks like this:

   ```sh
   systemctl --user stop web.service && mkdir -p ~/quadlet-old && mv ~/.config/containers/systemd/notes/web.container ~/quadlet-old/ && systemctl --user daemon-reload
   ```

   For root units, use `sudo systemctl` and `/root/quadlet-old`.
3. Read the plan, then deploy:

   ```sh
   dill --env-file env -f compose.pkl plan
   dill --env-file env -f compose.pkl up
   ```

If you have no variables, leave `--env-file` out. The plan fails while a unit still runs
one of the containers, and names it.

To go back, run `dill down`, move the files back, run `systemctl --user daemon-reload`
and start the units. Never run both on the same data.
