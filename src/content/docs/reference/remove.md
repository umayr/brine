---
title: Remove Brine
description: Uninstall Brine and its agents without losing your apps or their data.
---

Take Brine off your machines. Your apps keep running unless you remove them.

:::danger
Brine's data folder can hold your apps' data, in `local-agent/stacks`, and on another host
in the agent's `deploy` folder. Deleting these folders cannot be undone.
:::

## Before you start

1. Decide what happens to each stack. To remove one with its containers, use
   [**Teardown**](/stacks/remove/) while Brine still runs.
2. [Copy the data folder](/reference/upgrade/#copy-the-state-first). It holds your recipes,
   which [`dill`](/dill/start/) can deploy without Brine. A `./` folder in a copied recipe
   points beside the copy, so change it to the folder that holds the data.

## Remove the agents

On each paired host, in the page, open the host and press **Remove host**. That ends the
connection but stops nothing. Then, on that host:

```sh
docker stop -t 200 brine-agent && docker rm brine-agent
```

Use `podman` on a Podman host, with `sudo` if it runs as root.

## Remove Brine

| Installed with | Do |
|---|---|
| Docker or Podman | `docker stop -t 200 brine && docker rm brine` |
| Compose | `docker compose down` in Brine's folder |
| systemd | `sudo systemctl disable --now brine`, then remove `/etc/systemd/system/brine.service`, `/usr/local/bin/brine` and `/etc/brine` |

## Clean up

- Deploying leaves an empty marker volume on the engine. While it names a folder you
  deleted, `dill` refuses to change stacks. List it with
  `docker volume ls --filter label=dill.state-marker`, then `docker volume rm` it.
- The data folder is `/var/lib/brine`, or what `--data-dir` names. An agent's is
  `/var/lib/brine-agent`, or `~/brine-agent` without root. Delete them only after you have
  moved your apps' data elsewhere.
- Secret files are in `/var/lib/dill/secrets`, or the agent's `deploy` folder. Apps that
  use them cannot start again without them.
- Images that Brine kept for going back and for saved data, named `localhost/dill-kept/…`
  and `localhost/dill-snapshot/…`, use disk until you remove them.

## What changes afterwards

The engine still starts your containers by their restart policy. Nothing updates or backs
up your apps, and nothing sends alerts. An app that waits for
[storage](/recipes/data/#storage-markers) after a reboot stays stopped until you start it,
with `docker start` or `podman start`.
