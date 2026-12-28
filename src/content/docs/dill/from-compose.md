---
title: Move from Compose with Dill
description: Convert a Compose file, check it, and switch a running app to dill with its volumes.
---

Here you move a running Compose app to `dill` and keep its data. The app is down for a
short time while the containers are replaced. With Brine, use
[its Compose import](/start/from-compose/) instead.

You need `dill` and `dill-import`. A release has only `dill`, so build both from the
source with Go: `make dill` puts them in `bin/`.

## Convert

1. Save the Compose file as `compose.yaml`, note its project name, here `notes`, and copy
   its variables to a file `env`, each as `DILL_VAR_KEY=value` with `KEY` in capitals.
2. Convert:

   ```sh
   dill-import compose --compose-project notes --pin-volumes compose.yaml > compose.pkl
   ```

   `--pin-volumes` marks the volumes as external, so Dill uses them and never deletes
   them. For mounts such as `./data`, add `--project-dir` with the folder of the Compose
   file on the host.
3. Add `name = "notes"` if it is not there. Read every comment in the file.

The file can hold passwords from the Compose file, and so can `env`. Keep both private.

## Check

```sh
dill --env-file env -f compose.pkl validate
dill --env-file env -f compose.pkl cutover --compose-project notes
dill --env-file env -f compose.pkl plan
```

`cutover` changes nothing and lists what stands in the way. Running Compose containers
are expected there.

## Switch

1. **Back up** the volumes and folders. Dill does not back up data.
2. Note each old container's restart policy:

   ```sh
   docker inspect -f '{{.Name}} {{.HostConfig.RestartPolicy.Name}}' notes-web-1
   ```

3. Deploy:

   ```sh
   dill --env-file env -f compose.pkl up --take-over
   ```

Dill lists the old containers and asks. It stops them, renames them
`NAME.dill-taken-over` and starts its own. If those are not healthy, the old ones come
back. A volume that a container writes must be mounted at the same path.

If the recipe declares a subnet, stop the Compose app and remove its network first.

## Go back

```sh
dill --env-file env -f compose.pkl down
docker rename notes-web-1.dill-taken-over notes-web-1
docker update --restart unless-stopped notes-web-1
docker start notes-web-1
```

Use the policy you noted, and start what others depend on first. Never run the old and
new app on the same data. When you are happy, `docker rm` the old containers, not the
volumes.

To try the move beside the live app, convert without `--pin-volumes`, change the ports,
folders and fixed names, and use `-p copy` on every command.

## What changes

| Compose | In the recipe |
|---|---|
| No `restart` | `restart = "no"` |
| `${V}` | `dill.required("V")`: an unset variable is an error |
| `${V:-d}` | `dill.variable("V", "d")`: an empty value stays empty |
| A missing bind folder | `up` fails; Compose would make it |
| A finished one-shot service | Not run again unless it changed. Make it a [job](/recipes/fields/#job) |
| Health check times left out | The image's or engine's own |
| A port without a host port | `published = 0`, a free port |
| `links` | `dependsOn`; an alias is not made |
| `VERSION: 1.10` | `"1.1"`, with a comment |

## Left out, with a comment

`profiles` (the service is always deployed), `expose`, `scale`, `develop`, most of
`deploy`, `pull_policy`, the CPU and block I/O tuning keys, a service's `mac_address`,
and a few more. Each gets a comment with its line.

## Refused

The import fails, with each line, on:

| Compose | Do this |
|---|---|
| `build` | Build and push the image first |
| `env_file` | Use `environment` or `--env-file` |
| `secrets`, `configs` | Use `environment` or [secret files](/dill/commands/#secret-files) |
| `extends`, `include` | Make one file |
| `post_start`, `pre_stop` | Use jobs |
| `volumes_from`, `nocopy`, anonymous volumes | Declare a volume |
| Ports on IPv6, or a host port range for one port | One `"HOST:CONTAINER"` |
| Network options and drivers other than bridge | An external network, or [`macvlan`](/recipes/networks/) |
| `security_opt` other than `no-new-privileges`, `cap_add: [ALL]` | Remove, or list capabilities |
| Unknown keys | Remove them |

Other refusals name their line too. Fix a copy of the file, convert again, and add the
rest to the recipe by hand. The input is one YAML document of at most 1 MiB. Read the
plan: converting does not prove that the app behaves the same.
