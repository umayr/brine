# Source history

Keeps earlier versions of a workspace stack's files and restores them. **Restore
writes files only**: nothing is deployed, pushed or restored in volumes,
databases, variables or secret stores. Plan and apply afterwards to change what
runs.

It is off until you [turn it on](#turn-it-on), and works on Linux only, for a
single authenticated Brine that owns its data and archive on a local filesystem.
Git checkouts are not eligible. Engine ownership checks must succeed at review
and confirmation.

## Use it

- **Keep a version:** **History → Checkpoint**, review the entrypoint and files,
  **Retain source revision**. Unchanged source cannot be kept twice.
- **Restore:** **Restore** on the stack, pick a revision, review (optionally show
  the diff, which may reveal secrets), **Restore as new revision**. Unsaved edits
  are first kept as their own revision, so restoring r1 over edits writes r2
  (edits) and r3 (a copy of r1).

Reviews are tied to the stack, its files, history and your browser session, and
expire after five minutes. Deploy references in History are not health checks or
backups, and cannot be restored.

**Auto-Checkpoint** is off by default. **Settings → Source History** sets the
default for eligible stacks; it applies from the next save, copying nothing
retroactively. In a stack's History, **Enable**, **Disable** or **Use global
default**. It keeps changes saved from the browser, and those of an [update rule](deploying.md#updates-by-themselves)
under the rule's name, not Git pulls, outside writes or API token saves (those answer
`X-Brine-Source-Checkpoint: not-retained`). If keeping fails, the edit stays
saved and you are warned. If the result is `unknown`, check History before
retrying.

## Turn it on

1. Back up Brine's data.
2. Create an **empty 0700 archive** folder, and a **32 random bytes** key file,
   mode 0600, single link, in a separate 0700 folder. Brine never makes the key.
   Use canonical, symlink-free paths outside the data folder and outside each
   other, owned by Brine's user, with no group- or world-writable parent or ACL.
   In containers mount them at the same paths, the key read-only. Never put them
   in Git.
3. Initialize once, then start with the same paths and without the init flag:

   ```sh
   brine --init-source-history --data-dir <data> \
     --source-history-dir <archive> --source-history-key <key-file>
   ```

A missing or wrong key or a damaged archive is an error, **never a reason to
initialize again**. Back up the key separately: losing it or the archive is
permanent.

## What is kept, and limits

- Up to 128 files and 4 MiB per stack: `.pkl`, a root `PklProject` and plain files
  made in the editor, plus the entrypoint. Not Git state, receipts, variables,
  secrets, volumes or executable bits.
- Stacks and project files must be private (0700 folders, 0600 files). A folder
  holding Pkl that is not 0700, or one that another user owns or can write,
  makes history unavailable and the message names the fix. Links, hidden files,
  mount points and container-written files are left out or refused.
- A container running as Brine's user that can write a stack folder can add Pkl
  files there.
- The archive holds 100 objects and 256 MiB (up to 512 and 512 MiB, via
  `--source-history-max-objects` and `-bytes`) across stacks. No pruning exists.
  A restore may need two slots. Lowering a limit keeps history readable but blocks
  writes past it. Not a filesystem quota.
- Source is encrypted at rest but not redacted; it may contain secrets.
- A stack deleted and recreated does not see the old history.

## If a restore is interrupted

Reload History and look at the actual files. **Do not repeat an unknown write.**
If `stacks/.source-restore-<name>` remains, Brine fences the stack. Stop all
writers, keep both folders, the archive and key, and recover from a consistent
backup. Never delete the marker or start an empty archive.
