---
title: Move from Compose with Dill
description: Convert a Compose file, check it, and switch a running app to dill with its volumes.
---

Switch a running Compose app to `dill` and keep its data.

The app is down for a short time. With Brine, use [its Compose import](/start/from-compose/) instead. You need `dill`, and `dill-import`, which you build from the source with Go: `make dill`.

## Convert

1. Save the Compose file as `compose.yaml` and note its project name, here `notes`.
2. Copy its variables to a file `env`, each as `DILL_VAR_KEY=value` with `KEY` in capitals.
3. Convert:

   ```sh
   dill-import compose --compose-project notes --pin-volumes compose.yaml > compose.pkl
   ```

4. Add `name = "notes"` if it is not there, and read every comment.

`--pin-volumes` makes Dill use your volumes and never delete them. For mounts such as `./data`, add `--project-dir` with the Compose file's folder on the host.

Both files can hold passwords, so keep them private.

## Check

```sh
dill --env-file env -f compose.pkl validate
dill --env-file env -f compose.pkl cutover --compose-project notes
dill --env-file env -f compose.pkl plan
```

`cutover` changes nothing and lists what stands in the way. Running Compose containers are expected there.

## Switch

:::caution
Back up the volumes and folders first. Dill does not back up data.
:::

1. Note each old container's restart policy:

   ```sh
   docker inspect -f '{{.Name}} {{.HostConfig.RestartPolicy.Name}}' notes-web-1
   ```

2. Deploy, and confirm the list of old containers:

   ```sh
   dill --env-file env -f compose.pkl up --take-over
   ```

Dill stops them, renames them `NAME.dill-taken-over` and starts its own. If those are not healthy, the old ones come back.

## Go back

```sh
dill --env-file env -f compose.pkl down
docker rename notes-web-1.dill-taken-over notes-web-1
docker update --restart unless-stopped notes-web-1
docker start notes-web-1
```

Use the policy you noted, and start what others depend on first. Never run the old and new app on the same data. When you are happy, `docker rm` the old containers, not the volumes.

<details>
<summary>When the app behaves differently</summary>

Read the plan: converting does not prove that the app behaves the same.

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

`profiles` (the service is always deployed), `expose`, `scale`, `develop`, most of `deploy`, `pull_policy`, the CPU and block I/O tuning keys, a service's `mac_address` and a few more are left out. Each gets a comment with its line.

</details>

<details>
<summary>When the import refuses the file</summary>

Fix a copy, convert again, and add the rest to the recipe by hand.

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

Other refusals name their line too. The input is one YAML document of at most 1 MiB.

</details>

<details>
<summary>When a volume or a subnet is in the way</summary>

A volume that a container writes must be mounted at the same path. If the recipe declares a subnet, stop the Compose app and remove its network first.

</details>

<details>
<summary>Try it beside the live app</summary>

Convert without `--pin-volumes`, change the ports, folders and fixed names, and use `-p copy` on every command.

</details>
