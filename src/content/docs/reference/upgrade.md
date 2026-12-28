---
title: Upgrade or go back
description: Copy Brine's state, upgrade it, and return to the old version if you must.
---

Upgrade Brine so that you can return to the version you had. Your apps keep running;
only what Brine does by itself waits while it is stopped.

## Copy the state first

:::caution
This copy is the only sure way back. An older Brine may refuse or lose what a newer one
wrote.
:::

1. Read the [release notes](https://github.com/umayr/brine/releases) of every version you
   pass. Note yours, with `brine --version` or the image tag, and your flags.
2. Let running deploys end, then stop Brine: `docker stop brine`, `podman stop brine` or
   `sudo systemctl stop brine`.
3. Copy the data folder, here `/var/lib/brine`, and any folder that `--audit-dir` or
   `--metrics-history-dir` names:

   ```sh
   sudo sh -c 'umask 077; tar -C /var/lib/brine --exclude=./local-agent/stacks --exclude=./pkl -cpf /root/brine-before.tar .'
   ```

The copy holds keys and logins, so keep it private. It leaves out your apps' data in
`local-agent/stacks`, which the apps are using.

## Upgrade

| Installed with | Do |
|---|---|
| Docker or Podman | `docker rm brine`, then your `run` command with the new tag, the same flags and mounts |
| Compose | Change the tag, then `docker compose up -d` |
| Unraid | Change the tag in the template and apply |
| systemd | [Download](/start/install/) the new `brine`, check its sum, install it over the old one, start the service |

Then read Brine's log, sign in and check your stacks and history. A file Brine cannot read
is named in the log. Nothing is deployed again.

Agents on other hosts must be the same version. Brine has them upgrade themselves, one at
a time. Until then, a host shows **Refused** and its apps keep running. An agent that
Compose or systemd runs, or that is not in a container, you
[upgrade yourself](/hosts/settings/).

## Go back

1. Stop Brine, and in a container remove it.
2. Put the copy in place and keep the newer state aside:

   ```sh
   sudo mv /var/lib/brine /var/lib/brine-newer
   sudo install -d -m 0700 /var/lib/brine
   sudo tar -C /var/lib/brine -xpf /root/brine-before.tar
   ```

3. If `/var/lib/brine-newer/local-agent/stacks` exists, move it back. It is your apps'
   newest data:

   ```sh
   sudo mv /var/lib/brine-newer/local-agent/stacks /var/lib/brine/local-agent/stacks
   ```

4. Put back the other folders you copied. Start the old version, and the old agents on
   other hosts if they were upgraded.

Snapshots of Brine in `backups` are now in `brine-newer`. What you saved since the copy is
gone: stacks, edits, tokens and revoked tokens. Containers are not rolled back, so check
what runs before you deploy.

## When Brine names a damaged file

A file that "is damaged, or a newer Brine wrote it" is never changed. If you went back,
start the newer version again or follow the steps above. Otherwise restore that file from
a backup. Do not delete it: Brine would take what it held as never set.
