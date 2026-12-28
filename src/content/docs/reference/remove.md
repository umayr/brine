---
title: Remove Brine
description: Uninstall Brine and its agents without losing your apps or their data.
---

Take Brine off your machines and keep your apps running.

:::danger
Brine's data folder can hold your apps' data, in `local-agent/stacks`, or an agent's `deploy` folder. Deleting these folders cannot be undone.
:::

## Get ready

1. To remove a stack with its containers, use [**Teardown**](/stacks/remove/) while Brine still runs.
2. [Copy the data folder](/reference/upgrade/#copy-the-state-first). It holds your recipes, which [`dill`](/dill/start/) can deploy without Brine.
3. In copied recipes, change each `./` folder to the folder that holds the data.

## Remove the agents

1. In the page, open each paired host and press **Remove host**. This stops nothing.
2. On that host, remove the agent. Use `podman` on a Podman host, with `sudo` if it runs as root.

   ```sh
   docker stop -t 200 brine-agent && docker rm brine-agent
   ```

## Remove Brine itself

| Installed with | Do |
|---|---|
| Docker or Podman | `docker stop -t 200 brine && docker rm brine` |
| Compose | `docker compose down` in Brine's folder |
| systemd | `sudo systemctl disable --now brine`, then remove `/etc/systemd/system/brine.service`, `/usr/local/bin/brine` and `/etc/brine` |

Your containers still start by their restart policy. Nothing updates or backs them up, and nothing sends alerts.

<details>
<summary>Clean up folders, volumes and images</summary>

- The data folder is `/var/lib/brine`, or what `--data-dir` names. An agent's is `/var/lib/brine-agent`, or `~/brine-agent` without root. Delete them only after your apps' data is elsewhere.
- Secret files are in `/var/lib/dill/secrets`, or the agent's `deploy` folder. Apps that use them cannot start again without them.
- Kept images, `localhost/dill-kept/…` and `localhost/dill-snapshot/…`, use disk until you remove them.

</details>

<details>
<summary>When <code>dill</code> refuses to change a stack</summary>

Deploying leaves an empty marker volume on the engine. It blocks `dill` while it names a folder you deleted. List it, then `docker volume rm` it:

```sh
docker volume ls --filter label=dill.state-marker
```

</details>

<details>
<summary>When an app waits for its storage</summary>

An app that waits for a [storage marker](/recipes/data/#require-a-storage-marker) after a reboot stays stopped. Start it with `docker start` or `podman start`.

</details>
