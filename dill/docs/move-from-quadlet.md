# Move Quadlet units to Dill

For apps written as [Podman Quadlet](https://docs.podman.io/en/latest/markdown/podman-systemd.unit.5.html) files (`.container`, `.pod`, `.volume`, `.network`). Existing volumes are reused in place. Dill never adopts a running container: you stop the units yourself, and there is downtime between that and `dill up`.

The files are read as text and nothing in them is run. Together they are at most 1 MiB, and at most 100 files.

## Import

**In [Brine](../../README.md):** **Stacks → New stack → Paste Compose**. Choose or drop the files together, or paste them, each under a line with its name (`# web.container`); Brine sees that they are Quadlet. For a running app, give the folder they are in on the target.

**With the command line:**

```sh
dill-import quadlet --pin-volumes ~/.config/containers/systemd/shop > compose.pkl
```

Give folders or files. A folder is read with the folders in it. Add `--pin-volumes` when the units run now: volumes and networks then keep their engine names, containers keep theirs, and the command that stops the units is printed. It needs the folder the files are in on the engine's host. That is known when they are read from a folder systemd reads; for a copy, add `--project-dir /full/path`.

A pod that holds every container names the stack. Otherwise add `name = "shop"`, or Dill derives a name from the file's path.

Env files named by `EnvironmentFile=` are read from beside the units; in Brine, **Convert** asks for each.

## What converts

| Quadlet | Dill |
|---|---|
| `.container` | A service, named after the file |
| `.volume`, and `Volume=data.volume:/data` | A volume. Running: external, `systemd-data` or its `VolumeName`. New: managed |
| A bare volume name, such as `Volume=data:/data` | An external volume: it must exist |
| `.network`, and `Network=app.network` | A network. Running: external, by its engine name, unless it is removed with the unit |
| `Network=vpn.container` | `network { service = "vpn" }` |
| `.pod` and `Pod=` | Dill has no pods: one container holds the pod's ports and networks, and the others share its network. A pod's volumes go to all of them |
| `After=`, `Requires=`, `Wants=`, `BindsTo=` between the files | `dependsOn`. With only `After=` or `Wants=` it is not required |
| `Notify=healthy` on what is waited for | `healthy` |
| `[Service] Type=oneshot` on what is waited for | `completed` |
| `[Service] Restart=` | `restart`. `on-abnormal`, `on-abort` and `on-watchdog` become `on-failure` |
| `WantedBy=` without `Restart=` | `unless-stopped` |
| `Environment=`, `EnvironmentFile=` | `environment`; values of env files become variables |
| `$NAME`, `${NAME}` | The value from `[Service] Environment=`, else a variable |
| No `[Service] Restart=` or `WantedBy=` | `restart = "no"`: Dill's default is `unless-stopped` |
| Health check times left out | `null`, so the image's or engine's own apply |
| `AutoUpdate=` | Nothing updates by itself: see the note in the recipe |

`%n`, `%N`, `%p` and `%%` are resolved. So is `%h` for a root unit, or when the folder is under a user's `.config/containers/systemd`. Otherwise `%h` becomes the variable `HOME_FOLDER` and `%t` `RUNTIME_FOLDER`.

A [variable](recipe.md#variables) `NAME` of the recipe is `DILL_VAR_NAME` to `dill`: write the `env` file below so.

## Secrets

`Secret=name,type=env` becomes a variable of the stack. A variable is not a secret: for a password, use [secret files](secrets.md).

A **mounted** `Secret=` becomes a [secret file](secrets.md) of the stack, under `/run/secrets/`, with the user, group and `0440` mode it is given. Its value is not in the files: [store it](secrets.md) before you deploy. A recipe with secrets must name its stack, so one without a name takes a container's, and says so. A secret mounted elsewhere, or a second time in one container, is left out, and the recipe says so.

## What is left out or refused

What has no counterpart is named in the recipe's comments and in the report: `.kube`, `.build` and artifact units, timers and the jobs they start, drop-in folders, templates, waiting for units that are not among the files, and most of `[Unit]` and `[Service]`. Make a timer's work a [job](jobs.md).

The import fails, and lists each case with its file and line, on what would change what runs or who can reach it: `PodmanArgs=`, `GlobalArgs=`, user namespaces, security labels and profiles, `Rootfs=`, an image built by a `.build` file, keys it does not know, and units that wait for each other in a circle.

## Switch

1. **Back up** the volumes and mounted folders. Dill does not back up data.
2. Stop the units and move their files away, or systemd starts them again. A Quadlet unit cannot be disabled. Brine shows the command on the new stack's page and `dill-import` prints it:

   ```sh
   systemctl --user stop db.service web.service && mkdir -p ~/quadlet-old && mv /home/you/.config/containers/systemd/{db,web}.container ~/quadlet-old/ && systemctl --user daemon-reload
   ```

   Root units use `sudo systemctl` and `/root/quadlet-old`.
3. Read the plan, then deploy:

```sh
dill --env-file env -f compose.pkl plan
dill --env-file env -f compose.pkl up
```

Plan fails while a unit still runs one of the containers, and names the unit.

**Roll back:** `dill down`, move the files back, run `systemctl daemon-reload` and start the units. Never run both against the same data.
