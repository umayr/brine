---
title: Back up Brine
description: Back up Brine's own settings and stacks, check the backup and restore it.
---

Keep Brine's own stacks, settings and keys safe. This does not back up your apps' data: see [daily backups](/backups/daily/).

## Where backups are

With sign-in on, Brine takes a backup every day and keeps seven, in `backups` in its data folder. Change how often and how many, or turn them off, under **Settings → Backup**. Press **Backup** to make one now.

![Settings, Backup of Brine itself](shot:backup-settings)

:::danger
Backups sit on the same disk as what they hold and are not encrypted. Copy them elsewhere and encrypt them: they contain keys, Git and registry logins and password hashes.
:::

**History** there shows what failed. An [alert](/automation/alerts/) can tell you. The `--backup-dir`, `--backup-keep` and `--backup-interval` [flags](/reference/flags/) set these instead, and then you cannot change them in **Settings**.

**Not included:** containers, volumes and databases, the folders apps write under `local-agent/stacks`, other hosts' state, secret files, the provider policy, flags, external keys, token files and Git remotes.

## Restore Brine from a backup

The drill loads a backup into an empty folder and checks it. It starts no server. These commands are for the usual Docker install, with the container `brine` and its data in `/var/lib/brine`. Use the release that made the backup, and your backup's name:

```sh
docker stop brine
sudo mv /var/lib/brine /var/lib/brine-damaged
sudo install -d -m 0700 /var/lib/brine-drill
docker run --rm --entrypoint brine \
  -v /var/lib/brine-damaged/backups:/backups:ro \
  -v /var/lib/brine-drill:/var/lib/brine-drill \
  ghcr.io/umayr/brine:v%VERSION% \
  --restore-drill /backups/brine-20260101T000000.000000000Z \
  --restore-drill-dir /var/lib/brine-drill
```

With your own `--backup-dir`, mount that folder at `/backups`. Go on only if the drill ends without an error:

```sh
sudo mv /var/lib/brine-drill/data /var/lib/brine
sudo rmdir /var/lib/brine-drill
sudo test ! -d /var/lib/brine-damaged/local-agent/stacks ||
  sudo mv /var/lib/brine-damaged/local-agent/stacks /var/lib/brine/local-agent/
sudo test ! -d /var/lib/brine-damaged/backups ||
  sudo mv /var/lib/brine-damaged/backups /var/lib/brine/
docker start brine
```

With Podman, write `podman`. If you store webhooks or the audit log outside the data folder, move those folders from the drill back to their old paths, listed in `manifest.json`.

## After a restore

- Check what runs on each host before you deploy. Containers are not rolled back, so newer deploys look unrecorded. Never send an unresolved request again.
- Make a new API token and recovery codes, and revoke the metrics key. A restore brings back old logins, tokens and second factors.
- Restore onto one machine only: two Brines from one backup share an identity.
- Turn **Settings → Files** on again if you used it.

If the `hosts` folder in the data folder is damaged, Brine does not start. Restore it, or move it away and pair every host again. If the folder is missing, Brine starts with no paired hosts.

## Check a backup

Run the same release with `brine --restore-drill <backup> --restore-drill-dir <empty folder>`, and delete the folder afterwards: it holds your secrets. It proves the files load, not that your copy elsewhere or external keys can be recovered.

## Without Brine's backups

If they are off or refuse, or you need file ownership and ACLs kept:

1. Note the release, user, data folder, mounts and where keys are.
2. Stop Brine and everything else that writes its files.
3. Copy the data folder and all external stores and keys together, keeping ownership, encrypted.
4. Start Brine, and try the copy on an isolated machine with no production access.
