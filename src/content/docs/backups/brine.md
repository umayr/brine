---
title: Back up Brine
description: Back up Brine's own settings and stacks, check the backup and restore it.
---

Keep Brine's own stacks, settings and keys safe.

## Keep the backups

With sign-in on, Brine takes a backup every day and keeps seven, in `backups` in its data folder.

:::danger
Backups sit on the same disk and are not encrypted, with keys, logins and password hashes inside. Copy them elsewhere and encrypt them.
:::

1. Open **Settings → Backup** to change how often and how many, or turn them off.
2. Press **Backup** to make one now.
3. Check **History** there for failures, or set an [alert](/automation/alerts/).

![Settings, Backup of Brine itself](shot:backup-settings)

Did the server die? [Recover a dead server](/backups/server-died/).

**Not in a backup:** your apps' data ([back that up](/backups/daily/)), containers, volumes and databases. Nor are app folders under `local-agent/stacks`, other hosts' state, secret files, tokens of [secret providers](/reference/secret-stores/), the provider policy, flags, external keys, token files or Git remotes.

## Restore Brine from a backup

This is for the usual Docker install: container `brine`, data in `/var/lib/brine`. Use the release that made the backup, and your backup's name. With Podman, write `podman`.

:::caution
Restore onto one machine only. Two Brines from one backup share an identity.
:::

1. Run a drill. It loads the backup into an empty folder and checks it.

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

2. Go on only if the drill ends without an error. It names each link that leads outside the backed-up folder or nowhere. Those links are not restored. Put the files back and start Brine:

   ```sh
   sudo mv /var/lib/brine-drill/data /var/lib/brine
   sudo rmdir /var/lib/brine-drill
   sudo test ! -d /var/lib/brine-damaged/local-agent/stacks ||
     sudo mv /var/lib/brine-damaged/local-agent/stacks /var/lib/brine/local-agent/
   sudo test ! -d /var/lib/brine-damaged/backups ||
     sudo mv /var/lib/brine-damaged/backups /var/lib/brine/
   docker start brine
   ```

3. Make a new API token and recovery codes, and revoke the metrics key. A restore brings back old logins, tokens and second factors.
4. Check what runs on each host before you deploy. Containers are not rolled back, so newer deploys look unrecorded.
5. Never send an unresolved request again.
6. Turn **Settings → Files** on again if you used it.

<details>
<summary>If you changed the folders, or Brine does not start</summary>

With your own `--backup-dir`, mount that folder at `/backups`. If webhooks or the audit log are stored outside the data folder, move them from the drill back. `manifest.json` lists their old paths.

If the `hosts` folder in the data folder is damaged, Brine does not start. Restore it, or move it away and pair every host again. If the folder is missing, Brine starts with no paired hosts.

</details>

<details>
<summary>Check a backup without restoring it</summary>

Run the same release with `brine --restore-drill <backup> --restore-drill-dir <empty folder>`. Delete the folder afterwards: it holds your secrets. It proves that the files load, not that your copy elsewhere or external keys can be recovered.

</details>

<details>
<summary>Change backups with flags</summary>

The `--backup-dir`, `--backup-keep` and `--backup-interval` [flags](/reference/flags/) set these instead. You then cannot change them in **Settings**.

</details>

<details>
<summary>Copy the files yourself, without Brine's backups</summary>

Do this if backups are off or refuse, or you need file ownership and ACLs kept.

1. Note the release, user, data folder, mounts and where keys are.
2. Stop Brine and everything else that writes its files.
3. Copy the data folder and all external stores and keys together, keeping ownership, encrypted.
4. Start Brine, and try the copy on an isolated machine with no production access.

</details>
