---
title: Upgrade or go back
description: Copy Brine's state, upgrade it, and return to the old version if you must.
---

Upgrade Brine and keep a way back.

## Copy the state first

:::caution
This copy is the only sure way back. An older Brine may refuse or lose what a newer one wrote.
:::

1. Read the [release notes](https://github.com/umayr/brine/releases) of every version you pass. Note your version and flags.
2. Let deploys end, then stop Brine: `docker stop brine`, `podman stop brine` or `sudo systemctl stop brine`.
3. Copy the data folder, here `/var/lib/brine`. Keep the copy private: it holds keys and logins.

   ```sh
   sudo sh -c 'umask 077; tar -C /var/lib/brine --exclude=./local-agent/stacks --exclude=./pkl -cpf /root/brine-before.tar .'
   ```

4. Also copy folders that `--audit-dir` or `--metrics-history-dir` names.

## Upgrade

| Installed with | Do |
|---|---|
| Docker, Unraid or Podman | `docker rm brine`, then your `run` command with the new tag, the same flags and mounts |
| Compose | Change the tag, then `docker compose up -d` |
| systemd | [Download](/start/install/) the new `brine`, check its sum, install it over the old one, start the service |
| A stack in Brine | See [below](#when-brine-or-an-agent-runs-in-a-stack) |

Then read Brine's log, sign in and check your stacks and history.

## Go back

1. Stop Brine, and in a container remove it.
2. Put the copy in place and keep the newer state aside:

   ```sh
   sudo mv /var/lib/brine /var/lib/brine-newer
   sudo install -d -m 0700 /var/lib/brine
   sudo tar -C /var/lib/brine -xpf /root/brine-before.tar
   ```

3. If `/var/lib/brine-newer/local-agent/stacks` exists, move it back. It is your apps' newest data:

   ```sh
   sudo mv /var/lib/brine-newer/local-agent/stacks /var/lib/brine/local-agent/stacks
   ```

4. Put back your other copies. Start the old version, and the old agents if they were upgraded.

What you saved since the copy is gone, token revocations too. Snapshots of Brine in `backups` are now in `brine-newer`. Containers are not rolled back, so check what runs before you deploy.

## Fix a damaged file

If Brine says a file "is damaged, or a newer Brine wrote it":

- After going back, start the newer version again, or [use your copy](#go-back).
- Otherwise restore that file from a backup.

Do not delete it: Brine would take what it held as never set.

## When Brine or an agent runs in a stack

Brine refuses to replace its own container. Do it on the host:

1. In Brine, change the version in the recipe and save. Do not deploy it.
2. On the host, open a folder with the same recipe files.
3. Plan with the new image. Use the data volume and socket paths of Brine's own container:

   ```sh
   docker run --rm -v brine_data:/data \
     -v /var/run/docker.sock:/var/run/docker.sock \
     -v "$PWD":/recipe -w /recipe \
     --entrypoint dill ghcr.io/umayr/brine:v%VERSION% plan
   ```

4. Stop if the plan changes anything but Brine's own service. Variables, secret files and relative folders that Brine keeps are missing here.
5. Run the same command with `up` in place of `plan`.

An agent in a stack does not upgrade itself. Do the same on its host, with `-v /var/lib/brine-agent:/var/lib/brine-agent` in place of the data volume.

<details>
<summary>When a host shows Refused</summary>

Agents on other hosts must be Brine's version. Brine has them upgrade themselves, one at a time; their apps keep running. [Upgrade yourself](/hosts/settings/) an agent that Compose or systemd runs, or that is not in a container.

</details>

