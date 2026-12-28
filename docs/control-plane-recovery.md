# Backing up and restoring Brine

This covers Brine's own state, not your applications' data. See
[stack backups](stack-backups.md) and [snapshots](snapshots.md) for those.

## Snapshots

With sign-in on, Brine takes a snapshot a day and keeps seven, in `backups` in the
data folder. **That is the same disk as what they hold.** An owner changes how
often and how many, or turns them off, in **Settings → Backup**. These flags, or
the [settings file](settings-file.md), fix it instead:

| Flag | Meaning |
|---|---|
| `--backup-dir` | Another folder, absolute and outside every state folder. Created 0700; an existing one must be 0700 and Brine's. No group- or world-writable parent (not under `/tmp`), no extended ACL. `""` turns snapshots off |
| `--backup-keep` | At least 1 |
| `--backup-interval` | At least `1m`, or `0` for by hand only. With `--backup-dir` and `--backup-keep` and no interval, by hand only |

An overdue run starts at startup; a failed one is tried again after 10 minutes,
then after twice as long each time, up to the interval.

**Back up now** is on **Settings → Backup** (browser session only), or:

```sh
curl -X POST -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/backup
curl -H "Authorization: Bearer $BRINE_API_TOKEN" http://127.0.0.1:8080/api/backup   # history
```

**Brine does not copy snapshots off the host or encrypt them. Do both.**

[Alerts](alerts.md) can say that a backup failed. Attention shows failed or
overdue scheduled runs and an unreadable history; **Settings → Backup**, the log
and `history.json` in the backup folder (newest 100) say why.

## Restore

**Restore** on **Settings → Backup** shows the drill command and links here.

1. Stop Brine. Keep the damaged state aside. Snapshots in the data folder move
   with it: read them from its `backups` there.
2. On the target machine, as Brine's user, run the [drill](#restore-drill) into an
   empty folder. It must pass.
3. Move each `<target>/<role>` folder back to **its original path** (`sources` in
   `manifest.json`). If webhooks lived in the data folder, move
   `<target>/webhooks` back into it.
   **The snapshot does not hold `local-agent/stacks`**, what your apps keep in
   [relative binds](stack-files.md#relative-bind-mounts). If the folder you set
   aside has it, move it into the restored data folder before you start.
   To keep the older snapshots, move its `backups` there too.
4. Start the same Brine version. Check sign-in and that stacks and history read.
5. **Before deploying, check on the engine what actually runs.** Containers are
   not rolled back, only Brine's records and its agent's Dill journal. A stack
   deployed after the snapshot is reviewed as unrecorded. Unresolved requests stay
   unresolved: inspect the host, never resend.
6. Regenerate the API token, make new recovery codes and revoke the metrics key: a restore brings back old
   credentials and undoes later revocations.

**Restore onto one machine only.** The identity key travels with the snapshot, so
two Brines from one would share an identity and journal.

### In a container

For the [README's](../README.md#docker) Docker command, with your version and
snapshot (with Podman, `podman` for `docker`):

```sh
docker stop brine
sudo mv /var/lib/brine /var/lib/brine-damaged
sudo install -d -m 0700 /var/lib/brine-drill
docker run --rm --entrypoint brine \
  -v /var/lib/brine-damaged/backups:/backups:ro \
  -v /var/lib/brine-drill:/var/lib/brine-drill \
  ghcr.io/umayr/brine:v0.45.0 \
  --restore-drill /backups/brine-20260101T000000.000000000Z \
  --restore-drill-dir /var/lib/brine-drill
```

With a `--backup-dir` of your own, mount that folder at `/backups` instead.

Only if it exits without an error:

```sh
sudo mv /var/lib/brine-drill/data /var/lib/brine
sudo rmdir /var/lib/brine-drill
# Your apps' data, if there is any:
sudo test ! -d /var/lib/brine-damaged/local-agent/stacks ||
  sudo mv /var/lib/brine-damaged/local-agent/stacks /var/lib/brine/local-agent/
# The older snapshots, if they were in the data folder:
sudo test ! -d /var/lib/brine-damaged/backups ||
  sudo mv /var/lib/brine-damaged/backups /var/lib/brine/
docker start brine
```

## Restore drill

Run the same Brine version:

```sh
brine --restore-drill /backups/brine-20260101T000000.000000000Z \
  --restore-drill-dir /srv/brine-drill
```

It checks hashes, rebuilds each folder under the new, empty target, loads it and
exits non-zero on any mismatch. It starts no server, so it cannot
deploy, send webhooks or contact any target. **Delete the target afterwards: it
holds your secrets.** It proves the files load, not that your off-host copy,
mounts or external keys can be recovered.

## What a snapshot holds

**It is secret material**: credential hashes, the secret of one-time codes, pairing keys, stack source, saved
Git tokens and SSH keys, registry logins, and the webhook database **with its key**. Folders are
0700, files 0600.

| Path in the snapshot | Holds |
|---|---|
| `files/data` | Stacks and Git clones, recipes, added catalogs and which app each stack was made from, variables, credentials, paired `hosts`, `host-deploys`, `local-agent` (Dill journal, identity key, uploaded projects) |
| `files/data/history` | The [versions](source-history.md) of stacks' files |
| `files/data/audit` or `files/audit` | Audit log, one file for each [journal](audit-log.md#storage) |
| `files/data/webhooks` | Webhook database, lock and key, with [alert](alerts.md) keys |
| `files/data/git-credentials.json` | Git credentials |
| `files/data/git-settings.json` | Defaults for new repositories, and the hosts of submodules |
| `files/data/registry-logins.json` | Registry logins |
| `files/data/people.json` | [Personal token](security.md#personal-tokens) hashes and [who signed in](sign-in.md). A restore brings revoked tokens and disabled people back |
| `files/data/limited-tokens.json` | [Limited token](security.md#limited-tokens) hashes. A restore brings revoked ones back |
| `files/data/factors.json` | [Second factors](sign-in.md#a-second-factor), with the secret of one-time codes. A restore brings back removed factors and used recovery codes |
| `files/data/metrics-history.db` or `files/metrics-history` | Metrics history. |

`manifest.json` lists every file, mode, size and SHA-256.

**Not included:** the snapshots themselves; containers, volumes and databases; `local-agent/stacks` (what
your containers keep in [relative binds](stack-files.md#relative-bind-mounts));
`pkl` (Brine unpacks it from itself again);
paired hosts' own state; `--secrets-dir`; external keys, token files, the
provider policy, flags and environment; Git remotes.

A lost `<data-dir>/hosts` stops Brine from starting until you restore it, or
remove it and pair every host again.

## How a run behaves

Brine holds each stack's lock while copying (actions wait briefly), copies SQLite
databases online, re-reads files and retries up to three times on change, then
loads the copy before naming it `brine-<UTC time>`. Keep room for two copies.

It publishes nothing and leaves retention alone if a stack stays busy 30 seconds,
state keeps changing, a key or database cannot be copied, a file is unreadable or
special, or the copy does not load. A `.partial-*` folder after a crash is removed
by the next run. Retention keeps the newest `--backup-keep` that verify, never
removes the newest, and leaves damaged ones. Each run looks at the names and sizes
of all files in every kept snapshot, and reads their contents again once a week
and after Brine starts. Do not edit state by hand while
Brine runs: a multi-step change can escape the check.

## Without built-in snapshots

Use this if they are off, refuse, or you need ownership, ACLs or xattrs kept
(snapshots record modes only).

1. Record versions, user, data folder, mounts, external stores and where keys are
   (not the keys).
2. Stop **every** writer: Brine, automation and anything else touching the files.
   Never copy a live tree.
3. Copy the data folder and every external store and key as one set, keeping
   ownership, modes and ACLs, encrypted and access-controlled. Verify it, then
   start Brine.
4. Rehearse on an isolated, disposable installation with no production sockets,
   network or credentials. Missing or unreadable state means stop: do not
   initialize or regenerate anything, and do not deploy or replay requests.
