---
title: Recover a dead server
description: What to keep off the server, and how to bring Brine and its apps back on a new one.
---

Bring Brine and its apps back on a new server.

## Keep these somewhere else

Do this today. After the disk is gone, it is too late.

| Keep | Where it is |
|---|---|
| Brine's newest [backup](/backups/brine/), encrypted | `/var/lib/brine/backups` |
| Your apps' data | [Send it to another machine](/backups/offsite/) |
| Every secret, in your password manager | `/var/lib/dill/secrets/STACK/NAME` |
| Your `docker run` command or Compose file for Brine | You wrote it |

:::caution
Brine cannot show a password again, also not one that the catalog made up. Read it from its file now, as root.
:::

## Bring Brine back

1. Install Docker on the new server. Give it the old server's address or name.
2. Put the backup in `/root/brine-backup`, and load it with the release that made it:

   ```sh
   sudo install -d -m 0700 /var/lib/brine-drill
   docker run --rm --entrypoint brine \
     -v /root/brine-backup:/backups:ro \
     -v /var/lib/brine-drill:/var/lib/brine-drill \
     ghcr.io/umayr/brine:v%VERSION% \
     --restore-drill /backups/brine-20260101T000000.000000000Z \
     --restore-drill-dir /var/lib/brine-drill
   ```

3. If it ends without an error, move the files into place:

   ```sh
   sudo mv /var/lib/brine-drill/data /var/lib/brine
   sudo rmdir /var/lib/brine-drill
   ```

4. Start Brine with your own command. Sign in with your old password.

Other hosts connect again by themselves, if Brine has its old address. Their apps ran on all the time.

## Bring each app back

Do this for each stack that ran on the dead server.

1. Open the stack's **Variables** tab. Under **Secrets**, press **Change** and type each value again.
2. Press **Plan** and apply. The app starts empty.
3. Press **Stop**, and [put the data back](/backups/offsite/#get-the-data-back-on-another-host).
4. Press **Start**, and look at the app.

The backup also brought back old logins and tokens. [Replace them](/access/security/#protect-the-data).

<details>
<summary>You lost a database's password</summary>

Set a new one in **Secrets**. The old data still has the old password, so change it there too. For PostgreSQL, with your container and user:

```sh
docker exec feeds_db psql -U miniflux -c "ALTER USER miniflux PASSWORD 'the-new-one'"
```

Then press **Plan** and apply. An app's own encryption key cannot be replaced like this: without it, what it encrypted is lost.

</details>

<details>
<summary>An app keeps files in a folder beside its recipe</summary>

A folder such as `./data` is in `/var/lib/brine/local-agent/stacks/STACK`, and in no backup of Brine. Copy it back before you deploy.

</details>
