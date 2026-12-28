# Upgrading Brine, and going back

Your apps keep running while Brine is stopped; only what Brine does by itself
(schedules, auto-deploy, updates) waits. Read the
[release notes](https://github.com/umayr/brine/releases) of every version you
pass.

**Copy the state first: that copy is the only sure way back.** Brine reads what
an older version left, but an older Brine may refuse a file a newer one wrote, or
drop what it does not know when it saves.

## Copy the state first

1. Let running deploys end, then stop Brine: `docker stop brine`,
   `podman stop brine` or `sudo systemctl stop brine`.
2. Copy the data folder, here `/var/lib/brine`:

   ```sh
   sudo sh -c 'umask 077; tar -C /var/lib/brine --exclude=./local-agent/stacks --exclude=./pkl -cpf /root/brine-before.tar .'
   ```

   It holds passwords' hashes, keys and saved logins, so keep it private.
   `local-agent/stacks` is left out: it is what your apps keep in
   [relative binds](stack-files.md#relative-bind-mounts), and they are using it.
3. Copy what your flags keep elsewhere: `--audit-dir` and
   `--metrics-history-dir`.
4. Note the version you run (`brine --version`, or the image's tag) and its flags.

A [snapshot](control-plane-recovery.md) of Brine taken just before works too, and
is restored as that page says.

## Upgrade

| Installed with | Do |
|---|---|
| Docker or Podman | `docker rm brine`, then your `run` command with the new tag. Same flags and mounts |
| Compose | Change the tag, then `docker compose up -d` |
| Unraid | Change the tag in the template and apply |
| systemd | Download the new `brine` and [check its sum](../README.md#systemd), install it over the old one with the same command, then `sudo systemctl start brine` |

From a build of your own to the released file, also remove
`Environment=DILL_PKL_PATH=…` from your unit (`sudo systemctl daemon-reload`),
or Brine keeps using that `pkl` and not its own.

Then look at Brine's log: a file it cannot read is named there with what is off.
Sign in, and check that stacks and history are there.

Brine does not use an agent of another version, and has the
[agents of other hosts](hosts.md#upgrade) upgrade themselves.

A recipe keeps the version its first line names, and the new Brine reads it with
its own schema. Nothing is deployed again. When a release no longer reads an old
version, its notes say so
([which versions](../dill/docs/recipe.md#the-version-in-the-first-line)).

## From 0.45

- A stack is `host/name` in page addresses, the API and the
  [command line](command-line.md). `local` is Brine's own host. Change your
  scripts and bookmarks.
- So are the stacks of a group in a [settings file](settings-file.md). Brine does
  not start with a bare name there:

  ```pkl
  groups { ["home"] { "files" } }         // before
  groups { ["home"] { "local/files" } }   // after
  ```

- A host name that [cannot stand in an address](hosts.md#hosts-and-their-pages)
  is changed.
- The `host` labels of [`/metrics`](metrics.md) follow these names.
- Agents of v0.45.0 and older need the command on the host's page one last time.
  Until then their apps keep running, and Brine shows those hosts as
  **Refused**.

## From older versions

**From 0.39 or older,** or if you have not signed in with the password since: it
is not accepted. Set a new one with
[`--reset-owner-password`](../README.md#first-login).

**From 0.44 or older: rewrite every recipe.** 0.45 reads recipes written for
0.45.0 and later only. Your apps keep running, but a stack cannot be planned
until its recipe, and each shared file it imports, is rewritten as the
[recipe reference](../dill/docs/recipe.md) shows, with `dill:schema@0.45.0` in
the first line: a recipe writes fields and never a class name. The first plan
should then change nothing.

**From 0.42 or older:** a recipe has no `config { }`, and its ports and mounts
are under a name. A service without `restart` gets `unless-stopped`, where it
had `no`: write `restart = "no"` to leave it as it was, or let the plan recreate
it.

**From 0.42 or older: more is on without options.** Webhooks and alerts, metrics
history and a daily snapshot are on unless an option or the settings file says
otherwise, and an owner switches each one in Settings. Triggers and schedules set
up while `--webhooks-enabled` was on act again. Options you give mean what they
did.

## Go back

1. Stop Brine and, in a container, remove it (`docker rm brine`).
2. Put the copy in the place of the newer state, which you keep aside:

   ```sh
   sudo mv /var/lib/brine /var/lib/brine-newer
   sudo install -d -m 0700 /var/lib/brine
   sudo tar -C /var/lib/brine -xpf /root/brine-before.tar
   ```

   Snapshots in the data folder, its `backups`, are aside now too: keep them
   there until you no longer need them.

3. If `/var/lib/brine-newer/local-agent/stacks` exists, move it back. It is your
   apps' data, and the newest there is:

   ```sh
   sudo mv /var/lib/brine-newer/local-agent/stacks /var/lib/brine/local-agent/stacks
   ```

4. Put back the folders you copied in step 3 above, start the old version, and
   the old agents on other hosts if you had upgraded them.

Without the copy, Brine 0.39 and older do not accept a password that a newer one
has hashed: they use fewer rounds. Set a new one with
[`--reset-owner-password`](../README.md#first-login).

What was saved in Brine since the copy is gone from it: stacks, edits, tokens and
revocations. Containers are not rolled back. **Before deploying, check on the
engine what runs**: a stack deployed after the copy is reviewed as unrecorded.

The released `brine` leaves its Pkl in `<data-dir>/pkl`. A newer version removes
it once nothing runs it. An older Brine ignores the folder but puts it in its
backups (about 100 MB); you can delete it.

## Brine does not start, or names a file

A file that "is damaged, or a newer Brine wrote it" is never changed by Brine. If
you went back a version, start the newer one again or go back as above. If not,
stop Brine and restore that file from a backup. Do not delete it to get past the
message: Brine then takes what it held as never set.
